// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/probe"
)

// TestL4StoppedServerMustStayUp: a stack that was stopped as Refloat
// observed it holds servers, and a server that exits has not come back,
// whatever its exit code.
func TestL4StoppedServerMustStayUp(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	published := l4Shell(`echo 'nothing to serve'; exit 0`)
	published["ports"] = []map[string]any{{"proto": "tcp", "container_port": 80, "random": true}}
	restarted := l4Shell(`echo 'nothing to serve'; exit 0`, 80)
	restarted["restart_policy"] = "unless-stopped"
	for name, web := range map[string]map[string]any{"published port": published, "restart policy": restarted} {
		t.Run(name, func(t *testing.T) {
			web["state"] = "exited"
			run := newL4ShellHarness(t, map[string]map[string]any{"web": web}).runDrill(t, 4)
			if run.Status != "failed" || run.FailureKind != FailStart || !strings.Contains(run.Summary, "exited with code 0") {
				t.Errorf("L4 = %s/%s: %s; want failed/%s with the exit code", run.Status, run.FailureKind, run.Summary, FailStart)
			}
		})
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

// httpSpec is a library with one spec for the image demo-web, ready once
// it answers HTTP on /.
func httpSpec(t *testing.T) *probe.Library {
	t.Helper()
	dir := t.TempDir()
	spec := `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata:
  name: fixture-web
match:
  images: ["demo-web"]
restore:
  ready:
    http: { path: /, expect_status: 200, timeout: 10s }
checks:
  - name: page
    http: { path: /, expect_status: 200 }
`
	if err := os.WriteFile(filepath.Join(dir, "web.yaml"), []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	lib, err := probe.LoadLibrary(dir)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

// TestL4SpecPort: an HTTP check runs on the port observed, else on the one
// the image exposes. Without either the drill fails before it restores.
func TestL4SpecPort(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	t.Run("port of the image", func(t *testing.T) {
		web := l4Shell(`while :; do printf 'HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok' | nc -l -p 5432; done`)
		web["repo_digest"] = DefaultPostgresImage // exposes 5432
		h := newL4ShellHarness(t, map[string]map[string]any{"web": web})
		h.engine.SetProbes(httpSpec(t))
		wantEvidence(t, h.runDrill(t, 4), "probe", "app probe: web (spec fixture-web)")
	})
	t.Run("no port known", func(t *testing.T) {
		web := l4Shell(`sleep 600`)
		web["repo_digest"] = DefaultUtilityImage // exposes nothing
		h := newL4ShellHarness(t, map[string]map[string]any{"web": web})
		h.engine.SetProbes(httpSpec(t))
		run := h.runDrill(t, 4)
		if run.Status != "failed" || run.FailureKind != FailProbe || !strings.Contains(run.Summary, "no TCP port is known for web") {
			t.Errorf("L4 = %s/%s: %s; want failed/%s naming the missing port", run.Status, run.FailureKind, run.Summary, FailProbe)
		}
		transcript, err := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
		if err != nil || !strings.Contains(string(transcript), `"plan"`) || strings.Contains(string(transcript), "drill sandbox ready") {
			t.Errorf("the drill did not stop between the plan and the sandbox (%v):\n%s", err, transcript)
		}
	})
	t.Run("worker of the app's image", func(t *testing.T) {
		web := l4Shell(`exec nginx -g 'daemon off;'`)
		web["ports"] = []map[string]any{{"proto": "tcp", "container_port": 80, "host_port": 8090}}
		worker := l4Shell(`sleep 600`, 80)
		worker["image"] = "demo-web:1"
		h := newL4ShellHarness(t, map[string]map[string]any{"web": web, "a-worker": worker})
		h.engine.SetProbes(httpSpec(t))
		h.engine.settle = time.Second
		wantEvidence(t, h.runDrill(t, 4), "probe", "app probe: web (spec fixture-web)")
	})
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}
