// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/store"
)

// fakeSSH answers on port 22 the way an SSH server greets.
const fakeSSH = `nc -lk -p 22 -e echo SSH-2.0-demo & `

func l4Shell(script string, ports ...int) map[string]any {
	var observed []map[string]any
	for _, p := range ports {
		observed = append(observed, map[string]any{"proto": "tcp", "container_port": p})
	}
	return map[string]any{"entrypoint": []string{"/bin/sh", "-c"}, "cmd": []string{script}, "ports": observed}
}

// newL4ShellHarness is a stack of containers that run a shell script in the
// nginx image, by name. The one called web mounts the backed-up directory.
func newL4ShellHarness(t *testing.T, containers map[string]map[string]any) *harness {
	t.Helper()
	nodes := func(lab string) []l4Node {
		var out []l4Node
		for name, extra := range containers {
			attrs := map[string]any{
				"name": "demo-" + name + "-1", "image": "demo-" + name + ":1", "repo_digest": nginxTestImage,
				"state": "running", "compose_project": "demo", "compose_service": name,
			}
			if name == "web" {
				attrs["mounts"] = []map[string]any{
					{"type": "bind", "source": filepath.Join(lab, "html"), "destination": "/usr/share/nginx/html", "rw": true},
				}
			}
			for k, v := range extra {
				attrs[k] = v
			}
			out = append(out, l4Node{key: "e1/container/demo/" + name + "/1", attrs: attrs})
		}
		return out
	}
	return newL4FixtureWith(t, func(lab string) {
		if err := os.MkdirAll(filepath.Join(lab, "html"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lab, "html", "index.html"), []byte("<h1>demo</h1>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}, nodes, []string{"html"})
}

func wantEvidence(t *testing.T, run store.DrillRun, level, note string) {
	t.Helper()
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	if metrics["evidence_level"] != level || metrics["evidence_note"] != note || !strings.HasSuffix(run.Summary, "; "+note) {
		t.Errorf("evidence %v, %v, summary %q; want %s, %q", metrics["evidence_level"], metrics["evidence_note"], run.Summary, level, note)
	}
}

// TestL4WaitsForTheWebPort: an SSH server beside the app opens first and
// says nothing about it.
func TestL4WaitsForTheWebPort(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	run := newL4ShellHarness(t, map[string]map[string]any{
		"web": l4Shell(fakeSSH+`sleep 3; exec nginx -g 'daemon off;'`, 22, 80),
	}).runDrill(t, 4)
	wantEvidence(t, run, "http", "HTTP answer only: web (port 80)")
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

// TestL4DeadWebServerFails: the app dies at startup, with or without the
// container, while SSH answers.
func TestL4DeadWebServerFails(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	const dies = `sleep 3; echo 'DB_PASSWORD=invented-pw'; echo 'Migration Error: newer database'; `
	for name, c := range map[string]struct{ script, want string }{
		"container exits with code 0": {fakeSSH + dies + `exit 0`, "exited with code 0"},
		"container stays up":          {fakeSSH + dies + `wait`, "only SSH answers (port 22), port 3000 stayed closed"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newL4ShellHarness(t, map[string]map[string]any{"web": l4Shell(c.script, 22, 3000)})
			h.engine.readyTimeout = 8 * time.Second
			run := h.runDrill(t, 4)
			if run.Status != "failed" || run.FailureKind != FailStart {
				t.Fatalf("L4 = %s/%s: %s; want failed/%s", run.Status, run.FailureKind, run.Summary, FailStart)
			}
			for _, want := range []string{c.want, "Migration Error: newer database"} {
				if !strings.Contains(run.Summary, want) {
					t.Errorf("summary is missing %q: %s", want, run.Summary)
				}
			}
			if strings.Contains(run.Summary, "invented-pw") {
				t.Errorf("summary leaks a password from the log: %s", run.Summary)
			}
		})
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

// TestL4StopAfterChecksFails: an app that answers and then dies did not
// come back.
func TestL4StopAfterChecksFails(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newL4ShellHarness(t, map[string]map[string]any{
		"web": l4Shell(`nginx; sleep 5; echo 'cannot continue'; exit 3`, 80),
	})
	h.engine.settle = 10 * time.Second
	run := h.runDrill(t, 4)
	if run.Status != "failed" || run.FailureKind != FailStart ||
		!strings.Contains(run.Summary, "exited with code 3") || !strings.Contains(run.Summary, "cannot continue") {
		t.Errorf("L4 = %s/%s: %s; want failed/%s with the exit code and the log", run.Status, run.FailureKind, run.Summary, FailStart)
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

// TestL4TCPOnlyAppPasses: an app that is not HTTP stays drillable, and the
// result says that only its port was checked. A one-shot container that
// finished its work does not fail the drill.
func TestL4TCPOnlyAppPasses(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	setup := l4Shell(`echo prepared`)
	setup["state"] = "exited"
	run := newL4ShellHarness(t, map[string]map[string]any{
		"web":   l4Shell(`exec nc -lk -p 1883 -e true`, 1883),
		"setup": setup,
	}).runDrill(t, 4)
	wantEvidence(t, run, "port", "open port only: web (port 1883)")
	transcript, err := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if err != nil || !strings.Contains(string(transcript), "finished with exit code 0") {
		t.Errorf("transcript does not record the finished one-shot container (%v)", err)
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

// TestL4FailedOneShotFails: a one-shot container must finish its work.
func TestL4FailedOneShotFails(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	setup := l4Shell(`echo 'cannot prepare'; exit 2`)
	setup["state"] = "exited"
	run := newL4ShellHarness(t, map[string]map[string]any{
		"web":   l4Shell(`exec nginx -g 'daemon off;'`, 80),
		"setup": setup,
	}).runDrill(t, 4)
	if run.Status != "failed" || !strings.Contains(run.Summary, "exited with code 2") || !strings.Contains(run.Summary, "cannot prepare") {
		t.Errorf("L4 = %s/%s: %s; want failed with the exit code and the log", run.Status, run.FailureKind, run.Summary)
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}
