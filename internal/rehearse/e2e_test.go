// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/drill"
)

// e2eNginxImage pins the web half of the fixture stack (multi-arch index
// digest of nginx:1.27-alpine, the same pin as the drill package's L4
// tests).
const e2eNginxImage = "nginx@sha256:65645c7bb6a0661892a8b03b89d0743208a18dd2f3f17a54ef4b76fb8e2f2a10"

const e2eDump = `CREATE TABLE items (id integer PRIMARY KEY, label text);
INSERT INTO items VALUES (1, 'anchor'), (2, 'buoy'), (3, 'keel');
`

// e2eEnabled reports whether REFLOAT_E2E=1 asks for the end-to-end tests.
func e2eEnabled() bool { return os.Getenv("REFLOAT_E2E") == "1" }

// missingDep ends a test whose dependency is absent: a failure when
// REFLOAT_E2E=1, a skip otherwise.
func missingDep(t *testing.T, format string, args ...any) {
	t.Helper()
	if e2eEnabled() {
		t.Fatalf("REFLOAT_E2E=1 but "+format, args...)
	}
	t.Skipf(format, args...)
}

// e2eDocker returns a client for a reachable Docker daemon, closed when
// the test ends. It skips the test unless REFLOAT_E2E=1; needs names the
// test's dependencies in the skip message.
func e2eDocker(t *testing.T, needs string) *client.Client {
	t.Helper()
	if !e2eEnabled() {
		t.Skipf("set REFLOAT_E2E=1 to run (needs %s; CI runs it in its own step)", needs)
	}
	cli, err := client.New(client.FromEnv)
	if err != nil {
		missingDep(t, "docker unavailable: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := cli.Ping(ctx, client.PingOptions{}); err != nil {
		missingDep(t, "docker daemon unreachable: %v", err)
	}
	return cli
}

// e2eStack starts a demo-lab-shaped "production" project on the local
// daemon: nginx serving a bind-mounted html dir, postgres with a bind-
// mounted dump dir and its data dir in an anonymous volume, compose
// labels as `docker compose up` would set them. Everything is removed
// when the test ends. It returns the container IDs.
func e2eStack(t *testing.T, cli *client.Client, project, lab string) []string {
	t.Helper()
	ctx := context.Background()
	for _, ref := range []string{e2eNginxImage, drill.DefaultPostgresImage} {
		rc, err := cli.ImagePull(ctx, ref, client.ImagePullOptions{})
		if err != nil {
			t.Fatalf("pull %s: %v", ref, err)
		}
		if err := rc.Wait(ctx); err != nil {
			t.Fatalf("pull %s: %v", ref, err)
		}
		rc.Close()
	}
	labels := func(service string, extra map[string]string) map[string]string {
		l := map[string]string{
			"com.docker.compose.project":          project,
			"com.docker.compose.service":          service,
			"com.docker.compose.container-number": "1",
		}
		for k, v := range extra {
			l[k] = v
		}
		return l
	}
	specs := []struct {
		name string
		cfg  *container.Config
		host *container.HostConfig
	}{
		{project + "-db-1", &container.Config{
			Image:  drill.DefaultPostgresImage,
			Env:    []string{"POSTGRES_USER=demo", "POSTGRES_PASSWORD=e2e-not-a-real-secret", "POSTGRES_DB=demoapp"},
			Labels: labels("db", nil),
		}, &container.HostConfig{Binds: []string{filepath.Join(lab, "dumps") + ":/dumps"}}},
		{project + "-web-1", &container.Config{
			Image:  e2eNginxImage,
			Labels: labels("web", map[string]string{"com.docker.compose.depends_on": "db:service_started:false"}),
		}, &container.HostConfig{Binds: []string{filepath.Join(lab, "html") + ":/usr/share/nginx/html:ro"}}},
	}
	var ids []string
	for _, s := range specs {
		// A run killed before its cleanup leaves these names behind.
		_, _ = cli.ContainerRemove(ctx, s.name, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		resp, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Name: s.name, Config: s.cfg, HostConfig: s.host})
		if err != nil {
			t.Fatalf("create %s: %v", s.name, err)
		}
		id := resp.ID
		t.Cleanup(func() {
			_, _ = cli.ContainerRemove(context.Background(), id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		})
		if _, err := cli.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
			t.Fatalf("start %s: %v", s.name, err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestRehearseEndToEnd(t *testing.T) {
	cli := e2eDocker(t, "a Docker daemon and restic")

	// The lab: what the containers mount and what the backup holds.
	lab := e2eLab(t)
	repo := testRepo(t, backup.KindRestic, "e2e-repo-password", lab)
	pwFile := filepath.Join(t.TempDir(), "restic-pw")
	if err := os.WriteFile(pwFile, []byte("e2e-repo-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	const project = "rf-e2e"
	prod := e2eStack(t, cli, project, lab)

	// Rehearse with --keep --json, as a script driving the CLI would.
	t.Setenv("TMPDIR", t.TempDir())
	var out bytes.Buffer
	code, err := Run(context.Background(), Options{
		Project: project, Repos: []string{repo}, PasswordFile: pwFile,
		MaxWallClock: 10 * time.Minute, Keep: true, JSON: true, Env: os.Environ(),
	}, &out, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if code != ExitPassed || err != nil {
		t.Fatalf("Run = %d, %v; want %d\n%s", code, err, ExitPassed, out.String())
	}

	var res struct {
		Verdict  string          `json:"verdict"`
		Mounts   []MountCoverage `json:"mounts"`
		Metrics  map[string]any  `json:"metrics"`
		Closure  closure.Report  `json:"closure"`
		Evidence string          `json:"evidence"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.String())
	}
	if res.Verdict != "passed" || res.Metrics["containers_started"] != float64(2) {
		t.Errorf("verdict %s, containers_started %v", res.Verdict, res.Metrics["containers_started"])
	}
	covered := map[string]bool{}
	for _, m := range res.Mounts {
		covered[m.Container+" "+m.Dest] = m.Covered
	}
	for mount, want := range map[string]bool{
		"web /usr/share/nginx/html":   true,
		"db /dumps":                   true,
		"db /var/lib/postgresql/data": false, // anonymous volume, never backed up
	} {
		if got, ok := covered[mount]; !ok || got != want {
			t.Errorf("mount %s covered = %v (present %v); want %v", mount, got, ok, want)
		}
	}
	// The closure report names what no backup holds.
	for _, want := range []struct{ kind, subject string }{
		{closure.KindSecretRequired, "POSTGRES_PASSWORD"},
		{closure.KindUnbackedMount, "/var/lib/postgresql/data"},
		{closure.KindDBAuthNotVerified, "db"},
	} {
		found := false
		for _, f := range res.Closure.Findings {
			if f.Kind == want.kind && strings.Contains(f.Subject, want.subject) {
				found = true
			}
		}
		if !found {
			t.Errorf("closure lacks a %s finding about %s: %+v", want.kind, want.subject, res.Closure.Findings)
		}
	}

	// --keep left the store and the evidence bundle, but no credential.
	if res.Evidence == "" {
		t.Fatal("--keep: no evidence path in the JSON")
	}
	workspace := filepath.Dir(filepath.Dir(res.Evidence))
	for _, kept := range []string{res.Evidence, filepath.Join(workspace, "refloat.db")} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("--keep: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(workspace, "age.key")); !os.IsNotExist(err) {
		t.Errorf("--keep left the age key behind (stat err %v)", err)
	}

	// The text report of this run, quoted in docs/rehearse.md.
	var report Result
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	text, err := drill.ReadBundleFile(res.Evidence, "closure.txt")
	if err != nil {
		t.Fatalf("closure.txt: %v", err)
	}
	report.closureText = string(text)
	t.Logf("BEGIN rehearse report\n%sEND rehearse report", report.text())

	// The source stack was only read, and the sandbox is gone.
	for _, id := range prod {
		insp, err := cli.ContainerInspect(context.Background(), id, client.ContainerInspectOptions{})
		if err != nil || insp.Container.State == nil || !insp.Container.State.Running {
			t.Errorf("production container %s is no longer running (%v)", id[:12], err)
		}
	}
	runner, err := drill.NewDockerRunner("")
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	if left, err := runner.RemoveDrillObjects(context.Background(), 0); err != nil || left != 0 {
		t.Errorf("leak check: %d drill objects remained (%v)", left, err)
	}

	// A project whose mounts no backup covers fails as a drill (exit 1),
	// not as a setup error, and without --keep nothing is left behind.
	t.Setenv("TMPDIR", t.TempDir())
	out.Reset()
	code, err = Run(context.Background(), Options{
		Project: project, Repos: []string{testRepo(t, backup.KindRestic, "other-pw", t.TempDir())},
		Env: []string{"RESTIC_PASSWORD=other-pw"},
	}, &out, slog.New(slog.DiscardHandler))
	if code != ExitDrillFailed || err != nil || !strings.Contains(out.String(), "FAILED (snapshot_missing)") {
		t.Errorf("uncovered project: Run = %d, %v; want %d with FAILED (snapshot_missing)\n%s", code, err, ExitDrillFailed, out.String())
	}
	if left, _ := filepath.Glob(filepath.Join(os.Getenv("TMPDIR"), "refloat-rehearse-*")); len(left) != 0 {
		t.Errorf("workspace left behind: %v", left)
	}
}

// e2eLab writes what the fixture stack mounts: the html dir nginx
// serves and the dump dir postgres loads. It returns the lab dir.
func e2eLab(t *testing.T) string {
	t.Helper()
	lab := filepath.Join(t.TempDir(), "lab")
	for name, content := range map[string]string{
		"html/index.html":   "<h1>lab</h1>",
		"dumps/demoapp.sql": e2eDump,
	} {
		p := filepath.Join(lab, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return lab
}

// TestRehearseEndToEndBorgAndKopia rehearses the same stack from a borg
// and from a kopia repository. The kind changes only the inventory and
// the restore, so the verdict and the coverage must match restic's.
func TestRehearseEndToEndBorgAndKopia(t *testing.T) {
	cli := e2eDocker(t, "a Docker daemon, borg and kopia")

	lab := e2eLab(t)
	pwFile := filepath.Join(t.TempDir(), "repo-pw")
	if err := os.WriteFile(pwFile, []byte("e2e-repo-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const project = "rf-e2e"
	e2eStack(t, cli, project, lab)

	for _, kind := range []string{backup.KindBorg, backup.KindKopia} {
		t.Run(kind, func(t *testing.T) {
			repo := testRepo(t, kind, "e2e-repo-password", lab)
			t.Setenv("TMPDIR", t.TempDir())
			var out bytes.Buffer
			code, err := Run(context.Background(), Options{
				Project: project, Kind: kind, Repos: []string{repo}, PasswordFile: pwFile,
				MaxWallClock: 10 * time.Minute, JSON: true, Env: os.Environ(),
			}, &out, slog.New(slog.NewTextHandler(os.Stderr, nil)))
			if code != ExitPassed || err != nil {
				t.Fatalf("Run = %d, %v; want %d\n%s", code, err, ExitPassed, out.String())
			}
			var res struct {
				Verdict string          `json:"verdict"`
				Mounts  []MountCoverage `json:"mounts"`
				Metrics map[string]any  `json:"metrics"`
			}
			if err := json.Unmarshal(out.Bytes(), &res); err != nil {
				t.Fatalf("stdout is not JSON: %v\n%s", err, out.String())
			}
			if res.Verdict != "passed" || res.Metrics["containers_started"] != float64(2) {
				t.Errorf("verdict %s, containers_started %v", res.Verdict, res.Metrics["containers_started"])
			}
			var covered []string
			for _, m := range res.Mounts {
				if m.Covered {
					covered = append(covered, m.Container+" "+m.Dest)
				}
			}
			if strings.Join(covered, ",") != "db /dumps,web /usr/share/nginx/html" {
				t.Errorf("covered mounts = %v; want db /dumps and web /usr/share/nginx/html", covered)
			}
			if left, _ := filepath.Glob(filepath.Join(os.Getenv("TMPDIR"), "refloat-rehearse-*")); len(left) != 0 {
				t.Errorf("workspace left behind: %v", left)
			}
		})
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
