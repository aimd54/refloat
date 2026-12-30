// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

func TestNewestCoveringSnapshotTime(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := graph.New(st)
	repo, err := st.CreateBackupRepo("restic", "/backups/repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := store.Now()
	for id, when := range map[string]string{"aaaa1111": "2026-09-01T03:00:00Z", "bbbb2222": "2026-09-10T03:00:00Z"} {
		if _, err := g.UpsertNode(ts, graph.KindBackupSnapshot, "restic//backups/repo@"+id, "restic:test",
			map[string]any{"time": when, "paths": []string{"/srv/app"}, "bytes_processed": 42}); err != nil {
			t.Fatal(err)
		}
	}
	e := NewEngine(st, g, nil, nopBus{}, dir, slog.New(slog.DiscardHandler))

	id, size, at, err := e.newestCoveringSnapshot(mapping.Subject{RepoID: repo.ID, Path: "/srv/app/data"})
	if err != nil {
		t.Fatal(err)
	}
	if id != "bbbb2222" || size != 42 || !at.Equal(time.Date(2026, 9, 10, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("newest = %s, %d bytes, %s; want bbbb2222, 42 bytes, 2026-09-10T03:00:00Z", id, size, at)
	}
}

func TestBuildL4PlanRecordsUnmappedMounts(t *testing.T) {
	members := []store.Entity{
		l4Member(t, "web", map[string]any{
			"name": "demo-web-1", "image": "nginx:1.27-alpine", "repo_digest": "nginx@sha256:abc",
			"state": "running", "compose_service": "web",
			"mounts": []map[string]any{
				{"type": "bind", "source": "/srv/html", "destination": "/usr/share/nginx/html", "rw": false},
				{"type": "bind", "source": "/srv/conf", "destination": "/etc/nginx/conf.d", "rw": false},
			},
		}),
	}
	subjects := []mapping.Subject{{RepoID: "r1", Path: "/srv/html"}}

	plan, err := buildL4Plan("rf-drill-l4-x", members, nil, subjects, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []closure.Mount{{Container: "web", Dest: "/etc/nginx/conf.d", Source: "/srv/conf"}}
	if len(plan.unmapped) != 1 || plan.unmapped[0] != want[0] {
		t.Errorf("unmapped = %+v; want %+v", plan.unmapped, want)
	}
}

// closureFixture is a two-container stack: web (unpinned image, one
// secret, a restored dir, a single-file mount, an unmapped dir) and db
// (pinned postgres, one secret, data dir mapped only when withDataDir).
func closureFixture(t *testing.T, withDataDir bool) *l4Plan {
	t.Helper()
	members := []store.Entity{
		l4Member(t, "web", map[string]any{
			"name": "demo-web-1", "image": "nginx:latest",
			"state": "running", "compose_service": "web",
			"env": []string{"API_TOKEN=" + secret.Redacted},
			"mounts": []map[string]any{
				{"type": "bind", "source": "/srv/html", "destination": "/usr/share/nginx/html", "rw": false},
				{"type": "bind", "source": "/srv/conf/nginx.conf", "destination": "/etc/nginx/nginx.conf", "rw": false},
				{"type": "bind", "source": "/srv/certs", "destination": "/etc/certs", "rw": false},
			},
		}),
		l4Member(t, "db", map[string]any{
			"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": "postgres@sha256:def",
			"state": "running", "compose_service": "db",
			"env": []string{"POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER=demo"},
			"mounts": []map[string]any{
				{"type": "bind", "source": "/srv/pg", "destination": "/var/lib/postgresql/data", "rw": true},
			},
		}),
	}
	subjects := []mapping.Subject{
		{RepoID: "r1", Path: "/srv/html"},
		{RepoID: "r1", Path: "/srv/conf/nginx.conf"},
	}
	if withDataDir {
		subjects = append(subjects, mapping.Subject{RepoID: "r1", Path: "/srv/pg"})
	}
	plan, err := buildL4Plan("rf-drill-l4-x", members, nil, subjects, nil)
	if err != nil {
		t.Fatal(err)
	}
	// What resolveRestores records at run time.
	for _, v := range plan.Volumes {
		v.snapshotID = "abcdef1234567890"
		v.snapshotTime = time.Date(2026, 9, 21, 3, 0, 0, 0, time.UTC)
		if v.DumpPath == "/srv/conf/nginx.conf" {
			v.dropped = true
		}
	}
	return plan
}

func TestClosureInputFromPlan(t *testing.T) {
	plan := closureFixture(t, true)
	snapAt := time.Date(2026, 9, 21, 3, 0, 0, 0, time.UTC)

	// runL4 relaxed db's auth at boot and recorded it; closureInput
	// passes that record through unchanged.
	in := closureInput("demo", plan, nil, []string{"db"})

	if in.Service != "demo" {
		t.Errorf("service = %q", in.Service)
	}
	if want := []closure.Secret{{Container: "db", Var: "POSTGRES_PASSWORD"}, {Container: "web", Var: "API_TOKEN"}}; !slices.Equal(in.Secrets, want) {
		t.Errorf("secrets = %+v; want %+v", in.Secrets, want)
	}
	if want := []closure.Mount{{Container: "web", Dest: "/etc/certs", Source: "/srv/certs"}}; !slices.Equal(in.Unmapped, want) {
		t.Errorf("unmapped = %+v; want %+v", in.Unmapped, want)
	}
	if want := []closure.Mount{{Container: "web", Dest: "/etc/nginx/nginx.conf", Source: "/srv/conf/nginx.conf"}}; !slices.Equal(in.FileMounts, want) {
		t.Errorf("file mounts = %+v; want %+v", in.FileMounts, want)
	}
	if want := []closure.Image{{Container: "web", Ref: "nginx:latest"}}; !slices.Equal(in.UnpinnedImages, want) {
		t.Errorf("unpinned = %+v; want %+v", in.UnpinnedImages, want)
	}
	// Data dir restored and no dump: the copy may be torn.
	if want := []closure.DataDir{{Container: "db", DumpTool: "pg_dump"}}; !slices.Equal(in.LiveDataDirs, want) {
		t.Errorf("live data dirs = %v; want %v", in.LiveDataDirs, want)
	}
	if want := []string{"db"}; !slices.Equal(in.AuthRelaxed, want) {
		t.Errorf("auth relaxed = %v; want %v", in.AuthRelaxed, want)
	}
	// Restored volumes are sources; the dropped single file is not.
	want := []closure.Source{
		{Label: "web data at /usr/share/nginx/html", Path: "/srv/html", SnapshotID: "abcdef1234567890", Time: snapAt},
		{Label: "db data at /var/lib/postgresql/data", Path: "/srv/pg", SnapshotID: "abcdef1234567890", Time: snapAt},
	}
	if !slices.Equal(in.Sources, want) {
		t.Errorf("sources = %+v; want %+v", in.Sources, want)
	}

	// With a dump next to a restored data dir, runL4 skips the dump:
	// it is no source, and the data dir is no longer the only copy.
	dump := &dumpCandidate{path: "/srv/dumps/app.sql", snapshotID: "1234567890abcdef", mtime: snapAt.Add(-time.Hour)}
	in = closureInput("demo", plan, dump, []string{"db"})
	if len(in.LiveDataDirs) != 0 {
		t.Errorf("live data dirs with a dump = %v; want none", in.LiveDataDirs)
	}
	if len(in.Sources) != 2 {
		t.Errorf("skipped dump counted as a source: %+v", in.Sources)
	}
}

func TestClosureInputCountsAppliedDump(t *testing.T) {
	plan := closureFixture(t, false)
	dumpAt := time.Date(2026, 9, 12, 2, 0, 0, 0, time.UTC)
	dump := &dumpCandidate{path: "/srv/dumps/app.sql", snapshotID: "1234567890abcdef", mtime: dumpAt}

	// A run that stopped before boot relaxed nothing: no auth note, even
	// though db would have been relaxed.
	in := closureInput("demo", plan, dump, nil)

	wantDump := closure.Source{Label: "database dump", Path: "/srv/dumps/app.sql", SnapshotID: "1234567890abcdef", Time: dumpAt, Dump: true, Container: "db"}
	if len(in.Sources) != 2 || in.Sources[1] != wantDump {
		t.Errorf("sources = %+v; want the web volume then %+v", in.Sources, wantDump)
	}
	if want := []closure.Mount{
		{Container: "web", Dest: "/etc/certs", Source: "/srv/certs"},
		{Container: "db", Dest: "/var/lib/postgresql/data", Source: "/srv/pg"},
	}; !slices.Equal(in.Unmapped, want) {
		t.Errorf("unmapped = %+v; want %+v", in.Unmapped, want)
	}
	if len(in.LiveDataDirs) != 0 {
		t.Errorf("live data dirs = %v; want none (nothing restored a data dir)", in.LiveDataDirs)
	}
	if len(in.AuthRelaxed) != 0 {
		t.Errorf("auth relaxed = %v; want none (nothing was relaxed)", in.AuthRelaxed)
	}
}

// A restored MariaDB directory without a dump may be torn; a dump that went
// to another server does not change that.
func TestClosureInputMariaDBDataDir(t *testing.T) {
	plan := &l4Plan{
		Containers: []l4Container{{Name: "db", Image: "mariadb:11", Entrypoint: []string{"docker-entrypoint.sh"},
			Mounts: []l4Mount{{Dest: "/var/lib/mysql"}}}},
		Volumes: []*l4Volume{{Name: "v0"}},
		mounts:  map[string]map[string]string{"db": {"/var/lib/mysql": "v0"}},
	}
	want := []closure.DataDir{{Container: "db", DumpTool: "mariadb-dump or mysqldump"}}
	for _, dump := range []*dumpCandidate{nil, {engine: "postgres"}} {
		if in := closureInput("demo", plan, dump, nil); !slices.Equal(in.LiveDataDirs, want) {
			t.Errorf("dump %+v: live data dirs = %v; want %v", dump, in.LiveDataDirs, want)
		}
	}
	if in := closureInput("demo", plan, &dumpCandidate{engine: "mariadb"}, nil); len(in.LiveDataDirs) != 0 {
		t.Errorf("live data dirs with a dump = %v; want none", in.LiveDataDirs)
	}
}

// Secrets found in a command or a healthcheck keep their pseudo-names.
func TestClosureInputKeepsCommandSecrets(t *testing.T) {
	members := []store.Entity{
		l4Member(t, "cache", map[string]any{
			"name": "app-cache-1", "image": "redis:7.4", "repo_digest": "redis@sha256:abc",
			"state": "running", "compose_service": "cache",
			"cmd":              []string{"redis-server", "--requirepass", secret.Redacted},
			"has_healthcheck":  true,
			"healthcheck_test": "CMD-SHELL redis-cli -a " + secret.Redacted + " ping",
		}),
	}
	plan, err := buildL4Plan("rf-drill-l4-x", members, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	in := closureInput("app", plan, nil, nil)

	want := []closure.Secret{{Container: "cache", Var: "(cmd)"}, {Container: "cache", Var: "(healthcheck)"}}
	if !slices.Equal(in.Secrets, want) {
		t.Errorf("secrets = %+v; want %+v", in.Secrets, want)
	}
}

func TestRecordClosureWritesArtifacts(t *testing.T) {
	rec, err := newRecorder(t.TempDir(), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	// runL4 recorded that it started db on the drill pg_hba.conf.
	rc := &runContext{service: store.Service{Name: "demo"}, evidence: rec,
		metrics: map[string]any{"db_auth_relaxed": []string{"db"}},
		outside: []closure.Outside{{Name: "edge/caddy", NeededBy: "web",
			Unbacked: []closure.Mount{{Container: "edge/caddy", Dest: "/etc/caddy", Source: "/srv/caddy"}}}}}

	recordClosure(rc, closureFixture(t, false), nil)

	// db's data dir is unbacked and there is no dump: one blocker. Gaps:
	// two secrets, the unbacked /etc/certs, the single-file mount, web's
	// unpinned image and the mount of edge/caddy. Note: db's auth was relaxed.
	if rc.metrics["closure_blockers"] != 1 || rc.metrics["closure_gaps"] != 6 {
		t.Errorf("metrics = %v; want 1 blocker, 6 gaps", rc.metrics)
	}
	bundle, err := rec.Close()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ReadBundleFile(bundle, "closure.json")
	if err != nil {
		t.Fatal(err)
	}
	var report closure.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if report.Service != "demo" || len(report.Findings) != 8 || report.Findings[0].Severity != closure.SeverityBlocker {
		t.Errorf("closure.json = %+v", report)
	}
	text, err := ReadBundleFile(bundle, "closure.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(text), "Recovery closure report for demo\n") {
		t.Errorf("closure.txt = %q", text)
	}
	transcript, err := ReadBundleFile(bundle, "transcript.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(transcript), "1 blocker(s), 6 gap(s), 1 note(s)") {
		t.Errorf("transcript lacks the closure step: %s", transcript)
	}
}

// A drill that fails after planning still ships its closure report.
// No snapshot covers the mapping, so restic is never executed and the
// test needs neither restic nor docker.
func TestL4FailureStillWritesClosure(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := graph.New(st)
	ctID, err := g.UpsertNode(store.Now(), graph.KindContainer, "e1/container/app", "docker:e1", map[string]any{
		"name": "app", "image": "busybox:1.37", "state": "running",
		"mounts": []map[string]any{{"type": "bind", "source": "/srv/app/data", "destination": "/data", "rw": true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, _, err := st.EnsureServiceAuto("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceServiceMembers(svc.ID, []string{ctID}); err != nil {
		t.Fatal(err)
	}
	repo, err := st.CreateBackupRepo("restic", filepath.Join(dir, "repo"), nil)
	if err != nil {
		t.Fatal(err)
	}
	subject := mapping.Subject{RepoID: repo.ID, Path: "/srv/app/data"}.String()
	if err := st.CreateAssertedMapping(svc.ID, "backup_path", subject, "test fixture"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting("collector.restic", map[string]string{"path": "/nonexistent/restic"}); err != nil {
		t.Fatal(err)
	}
	h := &harness{st: st, g: g, engine: NewEngine(st, g, nil, nopBus{}, dir, slog.New(slog.DiscardHandler)), svcID: svc.ID, dir: dir}

	run := h.runDrill(t, 4)

	if run.Status != "failed" || run.FailureKind != FailSnapshotMissing {
		t.Fatalf("L4 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailSnapshotMissing, run.Summary)
	}
	raw, err := ReadBundleFile(run.EvidencePath, "closure.json")
	if err != nil {
		t.Fatalf("failed drill has no closure report: %v", err)
	}
	var report closure.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 1 || report.Findings[0].Kind != closure.KindUnpinnedImage {
		t.Errorf("findings = %+v; want only the unpinned busybox image", report.Findings)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	if metrics["closure_gaps"] != float64(1) || metrics["closure_blockers"] != float64(0) {
		t.Errorf("metrics = %v; want closure_gaps 1, closure_blockers 0", metrics)
	}
}
