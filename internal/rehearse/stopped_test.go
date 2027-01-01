// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/drill"
)

const stoppedSpec = `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata:
  name: stopped-web
match:
  images: ["no-such-image"]
  compose_service_hints: [web]
restore:
  ready:
    http: { path: /index.html, expect_status: 200, timeout: 20s }
checks:
  - name: page-from-the-backup
    http: { path: /saved.html, expect_status: 200 }
  - name: rows-from-the-backup
    sql: { engine: postgres, query: "SELECT count(*) FROM items", expect: "3" }
`

// TestRehearseEndToEndStoppedProject rehearses the fixture stack while it
// runs and once it is stopped: same verdict, same evidence. The probe spec
// asks for a page and rows that only the backup holds.
func TestRehearseEndToEndStoppedProject(t *testing.T) {
	cli := e2eDocker(t, "a Docker daemon and restic")
	lab := e2eLab(t)
	page := filepath.Join(lab, "html", "saved.html")
	if err := os.WriteFile(page, []byte("<h1>saved</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := testRepo(t, backup.KindRestic, "e2e-repo-password", lab)
	if err := os.Remove(page); err != nil {
		t.Fatal(err)
	}
	probes := t.TempDir()
	if err := os.WriteFile(filepath.Join(probes, "web.yaml"), []byte(stoppedSpec), 0o644); err != nil {
		t.Fatal(err)
	}

	const project = "rf-e2e"
	port := network.MustParsePort("79/tcp")
	prod := e2eStack(t, cli, project, lab, func(cfg *container.Config, host *container.HostConfig) {
		cfg.ExposedPorts = network.PortSet{port: {}}
		cfg.Cmd = []string{"sh", "-c", "echo 'server { listen 79; root /usr/share/nginx/html; }' > /etc/nginx/conf.d/default.conf; exec nginx -g 'daemon off;'"}
		host.PortBindings = network.PortMap{port: {{HostIP: netip.MustParseAddr("127.0.0.1")}}}
	})

	rehearse := func(state string) map[string]any {
		t.Helper()
		for _, id := range prod {
			insp, err := cli.ContainerInspect(context.Background(), id, client.ContainerInspectOptions{})
			if err != nil || insp.Container.State == nil || string(insp.Container.State.Status) != state {
				t.Fatalf("container %s is not %s (%v)", id[:12], state, err)
			}
		}
		t.Setenv("TMPDIR", t.TempDir())
		var out bytes.Buffer
		code, err := Run(context.Background(), Options{
			Project: project, Repos: []string{repo}, ProbesDir: probes,
			MaxWallClock: 10 * time.Minute, JSON: true, Env: append(os.Environ(), "RESTIC_PASSWORD=e2e-repo-password"),
		}, &out, slog.New(slog.NewTextHandler(os.Stderr, nil)))
		if code != ExitPassed || err != nil {
			t.Fatalf("%s: Run = %d, %v; want %d\n%s", state, code, err, ExitPassed, out.String())
		}
		var res struct {
			Metrics map[string]any `json:"metrics"`
		}
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return map[string]any{
			"evidence": res.Metrics["evidence_note"], "endpoints": res.Metrics["endpoint_checks"],
			"started": res.Metrics["containers_started"], "sql": res.Metrics["checks"], "tables": res.Metrics["tables_found"],
		}
	}

	running := rehearse("running")
	t.Logf("running: %v", running)
	if note, _ := running["evidence"].(string); !strings.HasPrefix(note, "app probe: web") {
		t.Errorf("evidence = %q; want the app probe of web", note)
	}
	for _, id := range prod {
		if _, err := cli.ContainerStop(context.Background(), id, client.ContainerStopOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if stopped := rehearse("exited"); !reflect.DeepEqual(stopped, running) {
		t.Errorf("the stopped project gives %v; want what it gives while it runs: %v", stopped, running)
	}

	runner, err := drill.NewDockerRunner("")
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	if left, err := runner.RemoveDrillObjects(context.Background(), 0); err != nil || left != 0 {
		t.Errorf("leak check: %d drill objects remained (%v)", left, err)
	}
}
