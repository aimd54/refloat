// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/restic"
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
// when the test ends. It returns the container IDs. adjust, when given,
// edits the web container before it is created.
func e2eStack(t *testing.T, cli *client.Client, project, lab string, adjust ...func(*container.Config, *container.HostConfig)) []string {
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
	for _, f := range adjust {
		f(specs[1].cfg, specs[1].host)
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
	calls := recordRestic(t)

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

	// The drill uses the snapshot list the inventory has just read.
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), " snapshots\n"); n != 1 {
		t.Errorf("the snapshots were listed %d times; want once:\n%s", n, raw)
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
	if note := res.Metrics["evidence_note"]; note != "HTTP answer only: web (port 80)" {
		t.Errorf("evidence_note = %v; want the HTTP answer of web", note)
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

// recordRestic puts a script in front of the restic binary that logs the
// arguments of every call, one call per line, to the file it returns.
func recordRestic(t *testing.T) string {
	t.Helper()
	bin, err := restic.ResolveBinary("")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	calls, script := filepath.Join(dir, "calls"), filepath.Join(dir, "restic")
	body := fmt.Sprintf("#!/bin/sh\necho \"$@\" >> '%s'\nexec '%s' \"$@\"\n", calls, bin)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REFLOAT_RESTIC_BIN", script)
	return calls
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

// e2eOutside starts containers around the fixture stack: a proxy of
// project rf-e2e-edge that publishes port 443 on a network it shares with
// web, a proxy on the host network, and 20 unrelated apps on the shared
// network. Their environment and labels hold marker. It returns the
// directory the shared proxy mounts as its configuration.
func e2eOutside(t *testing.T, cli *client.Client, webID string) string {
	t.Helper()
	ctx := context.Background()
	const shared = "rf-e2e-shared"
	// A run killed before its cleanup leaves the network behind.
	_, _ = cli.NetworkRemove(ctx, shared, client.NetworkRemoveOptions{})
	if _, err := cli.NetworkCreate(ctx, shared, client.NetworkCreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// web outlives this cleanup and holds the network.
		_, _ = cli.NetworkDisconnect(context.Background(), shared, client.NetworkDisconnectOptions{Container: webID, Force: true})
		if _, err := cli.NetworkRemove(context.Background(), shared, client.NetworkRemoveOptions{}); err != nil {
			t.Errorf("network %s left behind: %v", shared, err)
		}
	})
	conf := filepath.Join(t.TempDir(), "edge-conf")
	if err := os.MkdirAll(conf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(conf, "site.conf"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	start := func(project, service string, host *container.HostConfig, mode string) {
		t.Helper()
		name := project + "-" + service + "-1"
		_, _ = cli.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true})
		host.NetworkMode = container.NetworkMode(mode)
		resp, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{Name: name, HostConfig: host, Config: &container.Config{
			Image: e2eNginxImage, Entrypoint: []string{"sleep", "3600"}, StopSignal: "SIGKILL",
			Env: []string{"NOTE=" + marker},
			Labels: map[string]string{
				"com.docker.compose.project": project, "com.docker.compose.service": service,
				"com.docker.compose.container-number": "1", "demo.note": marker,
			},
		}})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		t.Cleanup(func() {
			_, _ = cli.ContainerRemove(context.Background(), resp.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		})
		if _, err := cli.ContainerStart(ctx, resp.ID, client.ContainerStartOptions{}); err != nil {
			t.Fatalf("start %s: %v", name, err)
		}
	}
	start("rf-e2e-edge", "gate", &container.HostConfig{
		Binds:        []string{conf + ":/etc/nginx/conf.d:ro"},
		PortBindings: network.PortMap{network.MustParsePort("443/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1")}}},
	}, shared)
	start("rf-e2e-hostedge", "nginx", &container.HostConfig{}, "host")
	for i := range 20 {
		start(fmt.Sprintf("rf-e2e-stranger%02d", i), "strangerapp", &container.HostConfig{Binds: []string{t.TempDir() + ":/stranger-data"}}, shared)
	}
	if _, err := cli.NetworkConnect(ctx, shared, client.NetworkConnectOptions{Container: webID}); err != nil {
		t.Fatal(err)
	}
	return conf
}

// TestRehearseEndToEndOutsideProject rehearses the fixture stack behind a
// proxy of another project: its configuration is a gap until a backup
// holds it, the verdict stays the drill's, and nothing is said about the
// unrelated containers on the same network except their number.
func TestRehearseEndToEndOutsideProject(t *testing.T) {
	cli := e2eDocker(t, "a Docker daemon and restic")
	lab := e2eLab(t)
	const project = "rf-e2e"
	prod := e2eStack(t, cli, project, lab, func(cfg *container.Config, host *container.HostConfig) {
		cfg.Env = append(cfg.Env, "NOTE="+marker)
		cfg.Labels["demo.note"] = marker
		host.PortBindings = network.PortMap{network.MustParsePort("80/tcp"): {{HostIP: netip.MustParseAddr("127.0.0.1")}}}
	})
	conf := e2eOutside(t, cli, prod[1])
	bare := testRepo(t, backup.KindRestic, "pw", lab)
	full := testRepo(t, backup.KindRestic, "pw", lab, conf)

	type outcome struct {
		Verdict  string             `json:"verdict"`
		Mounts   []MountCoverage    `json:"mounts"`
		Metrics  map[string]any     `json:"metrics"`
		Closure  closure.Report     `json:"closure"`
		Outside  []OutsideContainer `json:"outside"`
		NotCheck int                `json:"outside_not_checked"`
	}
	rehearse := func(t *testing.T, repo string, asJSON bool, needs ...string) (int, string, string, error) {
		t.Helper()
		t.Setenv("TMPDIR", t.TempDir())
		var out, logs bytes.Buffer
		code, err := Run(context.Background(), Options{
			Project: project, Repos: []string{repo}, Needs: needs, JSON: asJSON,
			MaxWallClock: 10 * time.Minute, Env: append(os.Environ(), "RESTIC_PASSWORD=pw"),
		}, &out, slog.New(slog.NewTextHandler(&logs, nil)))
		return code, out.String(), logs.String(), err
	}
	parse := func(t *testing.T, out string) outcome {
		t.Helper()
		var res outcome
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("stdout is not JSON: %v\n%s", err, out)
		}
		return res
	}
	outsideFindings := func(r closure.Report) (out []string) {
		for _, f := range r.Findings {
			if f.Kind == closure.KindOutsideMount || f.Kind == closure.KindOutsideUncertain {
				out = append(out, string(f.Severity)+" "+f.Subject)
			}
		}
		return out
	}
	check := func(t *testing.T, text string, banned ...string) {
		t.Helper()
		for _, b := range banned {
			if strings.Contains(text, b) {
				t.Errorf("the output contains %q:\n%s", b, text)
			}
		}
	}

	// The reason names the random host port, so only its fixed parts are compared.
	for _, c := range []struct {
		name, repo string
		gaps       float64
		covered    bool
		findings   []string
	}{
		{"configuration in no backup", bare, 2, false, []string{"gap rf-e2e-edge/gate /etc/nginx/conf.d", "info rf-e2e-hostedge/nginx"}},
		{"configuration backed up", full, 1, true, []string{"info rf-e2e-hostedge/nginx"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, logs, err := rehearse(t, c.repo, true)
			if code != ExitPassed || err != nil {
				t.Fatalf("Run = %d, %v; want %d\n%s%s", code, err, ExitPassed, out, logs)
			}
			check(t, out+logs, marker, "stranger")
			res := parse(t, out)
			if res.Verdict != "passed" || res.Metrics["closure_gaps"] != c.gaps || res.Metrics["containers_started"] != float64(2) || len(res.Mounts) != 3 {
				t.Errorf("verdict %s, metrics %v, %d mounts; want passed, %v gaps, 2 containers, 3 mounts", res.Verdict, res.Metrics, len(res.Mounts), c.gaps)
			}
			if got := outsideFindings(res.Closure); !slices.Equal(got, c.findings) {
				t.Errorf("outside findings = %q; want %q", got, c.findings)
			}
			if len(res.Outside) != 2 || res.NotCheck != 20 {
				t.Fatalf("outside = %+v, %d not checked; want 2 and 20", res.Outside, res.NotCheck)
			}
			gate, host := res.Outside[0], res.Outside[1]
			if gate.Name != "rf-e2e-edge/gate" || gate.NeededBy != "web" || gate.Uncertain ||
				!strings.HasPrefix(gate.Reason, "publishes container port 443 as port ") || !strings.HasSuffix(gate.Reason, " on network rf-e2e-shared, which web uses") {
				t.Errorf("outside[0] = %+v", gate)
			}
			want := OutsideMount{Dest: "/etc/nginx/conf.d", Source: conf, Covered: c.covered}
			if c.covered {
				want.Path = conf
			}
			if !slices.Equal(gate.Mounts, []OutsideMount{want}) {
				t.Errorf("mounts = %+v; want %+v", gate.Mounts, want)
			}
			if host.Name != "rf-e2e-hostedge/nginx" || !host.Uncertain || len(host.Mounts) != 0 {
				t.Errorf("outside[1] = %+v", host)
			}
		})
	}

	t.Run("text report", func(t *testing.T) {
		code, out, logs, err := rehearse(t, bare, false)
		if code != ExitPassed || err != nil {
			t.Fatalf("Run = %d, %v; want %d\n%s%s", code, err, ExitPassed, out, logs)
		}
		check(t, out+logs, marker, "stranger")
		for _, want := range []string{
			"\nNeeded from outside this project (not rehearsed, nothing here was restored)\n  rf-e2e-edge/gate: ",
			"\n    NO BACKUP  /etc/nginx/conf.d (" + conf + ")\n",
			"  Not checked: 20 other containers share a network",
			"  - web appears to depend on rf-e2e-edge/gate, which this rehearsal did not start.",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("text lacks %q:\n%s", want, out)
			}
		}
	})

	t.Run("named with --needs", func(t *testing.T) {
		code, out, logs, err := rehearse(t, full, true, "rf-e2e-stranger07/strangerapp")
		if code != ExitPassed || err != nil {
			t.Fatalf("Run = %d, %v; want %d\n%s%s", code, err, ExitPassed, out, logs)
		}
		check(t, out+logs, marker, "stranger06", "stranger08")
		res := parse(t, out)
		if got := outsideFindings(res.Closure); !slices.Contains(got, "gap rf-e2e-stranger07/strangerapp /stranger-data") {
			t.Errorf("outside findings = %q", got)
		}
		if res.NotCheck != 19 {
			t.Errorf("%d not checked; want 19", res.NotCheck)
		}
	})

	t.Run("unknown --needs", func(t *testing.T) {
		code, out, logs, err := rehearse(t, bare, true, "edge/absent")
		if code != ExitSetup || err == nil || !strings.Contains(err.Error(), "--needs edge/absent: no container outside the project has that name") {
			t.Fatalf("Run = %d, %v; want %d naming edge/absent\n%s", code, err, ExitSetup, out)
		}
		check(t, out+logs+err.Error(), marker, "stranger", "hostedge")
		if res := parse(t, out); res.Verdict != "error" {
			t.Errorf("verdict = %q; want error", res.Verdict)
		}
	})

	// The outside containers were never copied into a sandbox.
	runner, err := drill.NewDockerRunner("")
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	if left, err := runner.RemoveDrillObjects(context.Background(), 0); err != nil || left != 0 {
		t.Errorf("leak check: %d drill objects remained (%v)", left, err)
	}
}
