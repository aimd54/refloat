// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// newL4WebHarness is a stack of one nginx container serving a mapped
// html directory of mode 0750. extra overrides its attributes.
func newL4WebHarness(t *testing.T, extra map[string]any) *harness {
	t.Helper()
	prepare := func(lab string) {
		html := filepath.Join(lab, "html")
		if err := os.MkdirAll(html, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(html, "index.html"), []byte("<h1>demo</h1>"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(html, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	nodes := func(lab string) []l4Node {
		attrs := map[string]any{
			"name": "demo-web-1", "image": "nginx:1.27-alpine", "repo_digest": nginxTestImage,
			"state": "running", "compose_project": "demo", "compose_service": "web",
			"mounts": []map[string]any{
				{"type": "bind", "source": filepath.Join(lab, "html"), "destination": "/usr/share/nginx/html", "rw": true},
			},
			"ports": []map[string]any{{"proto": "tcp", "container_port": 80, "host_ip": "127.0.0.1", "host_port": 8090}},
		}
		for k, v := range extra {
			attrs[k] = v
		}
		return []l4Node{{key: "e1/container/demo/web/1", attrs: attrs}}
	}
	return newL4FixtureWith(t, prepare, nodes, []string{"html"})
}

// TestL4RestoresVolumeRootOwner: an app that does not run as root can
// only write its volume when the top directory keeps its owner and mode.
func TestL4RestoresVolumeRootOwner(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	want := fmt.Sprintf("%d:%d:750", os.Getuid(), os.Getgid())
	h := newL4WebHarness(t, map[string]any{
		"entrypoint": []string{"/bin/sh", "-c"},
		"cmd": []string{`got=$(stat -c %u:%g:%a /usr/share/nginx/html); echo "volume root $got"; ` +
			`[ "$got" = "` + want + `" ] && exec nginx -g 'daemon off;'`},
	})
	if run := h.runDrill(t, 4); run.Status != "passed" {
		t.Errorf("L4 = %s (%s): %s; want the volume root to be %s", run.Status, run.FailureKind, run.Summary, want)
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

// TestL4ServerErrorFailsGenericCheck: an app that accepts connections
// and answers every request with an error has not come back.
func TestL4ServerErrorFailsGenericCheck(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newL4WebHarness(t, map[string]any{
		"entrypoint": []string{"/bin/sh", "-c"},
		"cmd": []string{`echo 'server { listen 80; return 500; }' > /etc/nginx/conf.d/default.conf; ` +
			`echo log-marker; exec nginx -g 'daemon off;'`},
	})
	h.engine.serverErrorGrace = time.Second
	run := h.runDrill(t, 4)
	if run.Status != "failed" || run.FailureKind != FailProbe || !strings.Contains(run.Summary, "500") {
		t.Errorf("L4 = %s/%s: %s; want failed/%s naming HTTP 500", run.Status, run.FailureKind, run.Summary, FailProbe)
	}
	// The container's own output is in the bundle.
	logs, err := ReadBundleFile(run.EvidencePath, "logs-web.txt")
	if err != nil || !strings.Contains(string(logs), "log-marker") {
		t.Errorf("logs-web.txt = %q (%v); want the container's log tail", logs, err)
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

// TestBuildL4PlanWorkerPorts: a worker started from its app's image
// inherits the image's exposed port without serving it.
func TestBuildL4PlanWorkerPorts(t *testing.T) {
	member := func(name string, entrypoint []string, port map[string]any) store.Entity {
		return l4Member(t, name, map[string]any{
			"name": "demo-" + name + "-1", "image": "nextcloud:33", "state": "running",
			"compose_service": name, "entrypoint": entrypoint, "ports": []map[string]any{port},
		})
	}
	exposed := map[string]any{"proto": "tcp", "container_port": 80}
	published := map[string]any{"proto": "tcp", "container_port": 80, "host_port": 8080}
	ports := func(members ...store.Entity) map[string]int {
		plan, err := buildL4Plan("rf-drill-l4-x", members, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]int{}
		for _, ct := range plan.Containers {
			out[ct.Name] = len(ct.Ports)
		}
		return out
	}
	got := ports(member("app", nil, published), member("cron", []string{"/cron.sh"}, exposed))
	if got["app"] != 1 || got["cron"] != 0 {
		t.Errorf("ports to check = %v; want app 1, cron 0", got)
	}
	// Neither publishes the port: both may be servers, so both are checked.
	got = ports(member("app", nil, exposed), member("cron", []string{"/cron.sh"}, exposed))
	if got["app"] != 1 || got["cron"] != 1 {
		t.Errorf("ports to check with nothing published = %v; want app 1, cron 1", got)
	}
	// A replica runs the same command, so it serves the port as well.
	got = ports(member("app", nil, published), member("replica", nil, exposed))
	if got["replica"] != 1 {
		t.Errorf("ports to check for a replica = %v; want 1", got)
	}
}

// TestBuildL4PlanLeavesImageEnvToTheImage: a value the image itself
// carries is no secret to keep, whatever its name looks like.
func TestBuildL4PlanLeavesImageEnvToTheImage(t *testing.T) {
	plan, err := buildL4Plan("rf-drill-l4-x", []store.Entity{l4Member(t, "redis", map[string]any{
		"name": "demo-redis-1", "image": "valkey:9", "state": "running", "compose_service": "redis",
		"env":       []string{"VALKEY_VERSION=" + secret.Redacted, "REDIS_PASSWORD=" + secret.Redacted},
		"image_env": []string{"VALKEY_VERSION"},
	})}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct := plan.Containers[0]
	if want := []string{"REDIS_PASSWORD"}; !equalSlices(ct.Placeholder, want) {
		t.Errorf("placeholders = %v; want %v", ct.Placeholder, want)
	}
	if want := []string{"REDIS_PASSWORD=" + l4Placeholder}; !equalSlices(ct.Env, want) {
		t.Errorf("env = %v; want %v", ct.Env, want)
	}
}
