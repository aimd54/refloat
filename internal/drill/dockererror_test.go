// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/store"
)

// remoteRun is an L4 run on the runner "drill-box" at host.
func remoteRun(t *testing.T, host string) store.DrillRun {
	t.Helper()
	h := newL4Harness(t)
	if err := h.st.PutSetting("drill.runners", map[string]any{
		"profiles": []map[string]string{{"name": "drill-box", "docker_host": host}},
	}); err != nil {
		t.Fatal(err)
	}
	d, err := h.st.CreateDrill(h.svcID, 4, DefaultSchedule(4), nil, "", "", "drill-box")
	if err != nil {
		t.Fatal(err)
	}
	h.engine.execute(d, "manual")
	runs, err := h.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1})
	if err != nil || len(runs) != 1 {
		t.Fatalf("drill runs: %v %v", runs, err)
	}
	return runs[0]
}

func wantFailure(t *testing.T, run store.DrillRun, kind string, wants ...string) {
	t.Helper()
	if run.Status != "failed" || run.FailureKind != kind {
		t.Fatalf("run = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, kind, run.Summary)
	}
	for _, want := range wants {
		if !strings.Contains(run.Summary, want) {
			t.Errorf("summary lacks %q: %s", want, run.Summary)
		}
	}
}

func TestUnreachableRunnerIsNamed(t *testing.T) {
	for _, tc := range []struct{ name, host, want string }{
		{"refused", "tcp://admin:box-password@127.0.0.1:1", "127.0.0.1:1"},
		{"invalid address", "tcp://admin:box-password@127.0.0.1:port", "address is not valid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := remoteRun(t, tc.host)
			wantFailure(t, run, FailStart, `runner "drill-box"`, tc.want)
			if strings.Contains(run.Summary+bundleText(t, &run, "transcript.jsonl"), "box-password") {
				t.Errorf("the run shows the password: %s", run.Summary)
			}
		})
	}
}

// taggedImages serves an engine that has the images pinned by digest only.
func taggedImages(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.47")
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			return
		}
		if !strings.Contains(r.URL.Path, "@sha256:") {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such image"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": "sha256:aa"})
	}))
	t.Cleanup(srv.Close)
	return "tcp://" + srv.Listener.Addr().String()
}

func TestImageAbsentFromRunnerNamesItsEngine(t *testing.T) {
	host := taggedImages(t)
	docker, err := NewDockerRunner(host)
	if err != nil {
		t.Fatal(err)
	}
	defer docker.Close()
	docker.name = "drill-box"
	plan := &l4Plan{Containers: []l4Container{{Name: "web", Image: "registry.internal/web:1"}}}
	err = (&Engine{}).ensureL4Images(context.Background(), docker, plan, DefaultUtilityImage, &runContext{})
	if Classify(err) != FailStart {
		t.Fatalf("ensureL4Images = %v; want %s", err, FailStart)
	}
	for _, want := range []string{"registry.internal/web:1", `the Docker engine of runner "drill-box" (` + host + ")", "never pull by tag"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
}

// refusingProxy answers like docs/socket-proxy.md's proxy when it refuses
// the calls whose method and path contain refused, and like Docker otherwise.
func refusingProxy(t *testing.T, refused string) *DockerRunner {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Method+" "+r.URL.Path, refused) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("<html><body><h1>403 Forbidden</h1>\nRequest forbidden by administrative rules.\n</body></html>\n"))
			return
		}
		w.Header().Set("Api-Version", "1.47")
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"authorization denied by plugin"}`))
			return
		}
		_, _ = w.Write([]byte(`{"Id":"` + strings.Repeat("ab", 32) + `"}`))
	}))
	t.Cleanup(srv.Close)
	docker, err := NewDockerRunner("tcp://" + srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { docker.Close() })
	docker.name = "drill-box"
	return docker
}

func TestProxyRefusalNamesTheCall(t *testing.T) {
	ctx, id := context.Background(), strings.Repeat("ab", 32)
	for _, tc := range []struct {
		refused, want string
		call          func(*DockerRunner) error
	}{
		{"/networks/create", "POST /networks/create", func(r *DockerRunner) error {
			_, err := r.CreateNetwork(ctx, DrillPrefix+"net")
			return err
		}},
		{"/archive", "PUT /containers/{id}/archive", func(r *DockerRunner) error {
			return r.CopyTarTo(ctx, id, "/", strings.NewReader("tar"))
		}},
		{"/exec/", "POST /exec/{id}/start", func(r *DockerRunner) error {
			_, _, err := r.Exec(ctx, id, []string{"true"}, nil, nil)
			return err
		}},
	} {
		t.Run(tc.want, func(t *testing.T) {
			docker := refusingProxy(t, tc.refused)
			err := tc.call(docker)
			if err == nil {
				t.Fatal("the refused call succeeded")
			}
			for _, want := range []string{"refuses the call " + tc.want + " ", `runner "drill-box"`, "docs/socket-proxy.md"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error lacks %q: %v", want, err)
				}
			}
			if strings.Contains(err.Error(), "<html>") {
				t.Errorf("error holds the proxy's page: %v", err)
			}
			// Docker's own refusal keeps its message.
			if err := docker.RemoveNetwork(ctx, DrillPrefix+"net"); err == nil || !strings.Contains(err.Error(), "authorization denied by plugin") {
				t.Errorf("RemoveNetwork = %v; want Docker's message", err)
			}
		})
	}
}
