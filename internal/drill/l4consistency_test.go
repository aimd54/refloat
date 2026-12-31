// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/secret"
)

// --- integration: a restored postgres data dir --------------------------

// pgDataDirFixture initialises a real postgres data directory at
// dest/data with the docker CLI, loads fixtureDump into database
// demoapp, and stops the server cleanly. With corrupt, it then
// overwrites the tuple area of the items table's first page with random
// bytes. It runs as the image's postgres user and leaves the data dir
// world-readable, so restic (running as the test user) can back it up
// and t.TempDir can delete it. Only dest/data is left behind: a .sql
// file anywhere in the snapshot would be picked up as a database dump.
// With a non-empty pw, TCP logins from any host need that password
// (scram-sha-256), as in a cluster the official image initialised;
// socket logins stay trusted, so the fixture itself (and the drill's
// own checks) can still connect.
func pgDataDirFixture(t *testing.T, dest string, corrupt bool, pw string) {
	t.Helper()
	pgDataDirFixtureOn(t, DefaultPostgresImage, dest, corrupt, pw)
}

// pgDataDirFixtureOn is pgDataDirFixture with the server of another image.
func pgDataDirFixtureOn(t *testing.T, image, dest string, corrupt bool, pw string) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI unavailable")
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dest, 0o777); err != nil {
		t.Fatal(err)
	}
	sqlPath := filepath.Join(dest, "fixture.sql")
	if err := os.WriteFile(sqlPath, []byte(fixtureDump), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `set -e
if [ -n "$PGPW" ]; then printf '%s\n' "$PGPW" >/tmp/pw; initdb -D /fx/data -U demo --auth-local=trust --auth-host=scram-sha-256 --pwfile=/tmp/pw >/dev/null; echo 'host all all all scram-sha-256' >>/fx/data/pg_hba.conf; else initdb -D /fx/data -U demo --auth=trust >/dev/null; fi
pg_ctl -D /fx/data -w -o "-c listen_addresses=''" start >/dev/null
createdb -U demo demoapp
psql -q -U demo -d demoapp -v ON_ERROR_STOP=1 -f /fx/fixture.sql
rel=$(psql -U demo -d demoapp -tAc "SELECT pg_relation_filepath('items')")
pg_ctl -D /fx/data -w -m fast stop >/dev/null
if [ "$CORRUPT" = 1 ]; then
  dd if=/dev/urandom of="/fx/data/$rel" bs=1 seek=7900 count=292 conv=notrunc 2>/dev/null
fi
chmod -R a+rwX /fx/data
`
	flag := "0"
	if corrupt {
		flag = "1"
	}
	cmd := exec.Command("docker", "run", "--rm", "--user", "postgres", "-e", "CORRUPT="+flag, "-e", "PGPW="+pw,
		"-v", dest+":/fx", "--entrypoint", "sh", image, "-c", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build postgres data dir fixture: %v\n%s", err, out)
	}
	if err := os.Remove(sqlPath); err != nil {
		t.Fatal(err)
	}
}

// newL4DataDirHarness is a one-container stack whose postgres data dir
// (not a dump) is the backup: the path most homelabs take. conf is
// appended to its postgresql.conf.
func newL4DataDirHarness(t *testing.T, corrupt bool, conf string) *harness {
	t.Helper()
	nodes := func(lab string) []l4Node {
		return []l4Node{{
			key: "e1/container/demo/db/1",
			attrs: map[string]any{
				"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
				"state": "running", "compose_project": "demo", "compose_service": "db",
				"env": []string{"POSTGRES_DB=demoapp", "POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER=demo"},
				"mounts": []map[string]any{
					{"type": "bind", "source": filepath.Join(lab, "data"), "destination": "/var/lib/postgresql/data", "rw": true},
				},
			},
		}}
	}
	return newL4FixtureWith(t, func(lab string) {
		pgDataDirFixture(t, lab, corrupt, "")
		f, err := os.OpenFile(filepath.Join(lab, "data", "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(conf); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}, nodes, []string{"data"})
}

func TestL4RestoredDataDirIsConsistencyChecked(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	h := newL4DataDirHarness(t, false, "")

	run := h.runDrill(t, 4)
	transcript, _ := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s\n%s", run.Status, run.FailureKind, run.Summary, transcript)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	if metrics["consistency"] != "passed" {
		t.Errorf("consistency = %v; want passed\n%s", metrics["consistency"], transcript)
	}
	raw, err := ReadBundleFile(run.EvidencePath, "closure.json")
	if err != nil {
		t.Fatal(err)
	}
	var report closure.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range report.Findings {
		found = found || f.Kind == closure.KindLiveDataDir
	}
	if !found {
		t.Errorf("closure report lacks %s: %+v", closure.KindLiveDataDir, report.Findings)
	}
	if left, err := docker.RemoveDrillObjects(context.Background(), 0); err != nil || left != 0 {
		t.Errorf("leak check: %d drill objects remained (%v)", left, err)
	}
}

// TestL4RestoredDataDirWithMovedPort: the port can come from the restored
// postgresql.conf, which no observed command or variable shows.
func TestL4RestoredDataDirWithMovedPort(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	h := newL4DataDirHarness(t, false, "\nport = 5433\n")
	h.engine.SetProbes(probeLibForTest(t, "postgres*", "= 3"))
	run := h.runDrill(t, 4)
	defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
	transcript := bundleText(t, &run, "transcript.jsonl")
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s\n%s", run.Status, run.FailureKind, run.Summary, transcript)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	if metrics["consistency"] != "passed" {
		t.Errorf("consistency = %v; want passed\n%s", metrics["consistency"], transcript)
	}
	if !strings.Contains(transcript, `"step":"check:items-present"`) {
		t.Errorf("the spec's SQL check did not run:\n%s", transcript)
	}
	if !strings.Contains(bundleText(t, &run, "logs-db.txt"), "port 5433") {
		t.Error("the restored server did not listen on 5433")
	}
}

func TestL4CorruptDataDirIsProbeFailure(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	h := newL4DataDirHarness(t, true, "")

	run := h.runDrill(t, 4)
	transcript, err := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "failed" || run.FailureKind != FailProbe {
		t.Fatalf("L4 = %s/%s; want failed/%s (%s)\n%s", run.Status, run.FailureKind, FailProbe, run.Summary, transcript)
	}
	if !strings.Contains(run.Summary, "pg_amcheck found corruption") {
		t.Errorf("summary = %q", run.Summary)
	}
	if !strings.Contains(string(transcript), `"step":"consistency"`) {
		t.Errorf("transcript lacks the consistency step")
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

// TestL4AppAuthenticatesAfterRestoredDataDir is the restored-PGDATA half
// of Part A's TestL4AppAuthenticatesAfterDumpall: the restored cluster
// keeps a production password that no backup holds, the app logs in
// over TCP with the placeholder, and only the drill pg_hba.conf lets it
// in. The fixture's own pg_hba.conf demands that password over TCP.
func TestL4AppAuthenticatesAfterRestoredDataDir(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	dsn := "postgres://demo:" + secret.Redacted + "@db:5432/demoapp"
	nodes := func(lab string) []l4Node {
		return []l4Node{
			{
				key: "e1/container/demo/db/1",
				attrs: map[string]any{
					"name": "demo-db-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
					"state": "running", "compose_project": "demo", "compose_service": "db",
					"env": []string{"POSTGRES_DB=demoapp", "POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER=demo"},
					"mounts": []map[string]any{
						{"type": "bind", "source": filepath.Join(lab, "data"), "destination": "/var/lib/postgresql/data", "rw": true},
					},
				},
			},
			{
				key: "e1/container/demo/app/1",
				attrs: map[string]any{
					"name": "demo-app-1", "image": "postgres:16-alpine", "repo_digest": DefaultPostgresImage,
					"state": "running", "compose_project": "demo", "compose_service": "app",
					"env":              []string{"DATABASE_URL=" + dsn},
					"entrypoint":       []string{"/bin/sh", "-c"},
					"cmd":              []string{`psql "$DATABASE_URL" -tAc 'SELECT count(*) FROM items' && exec sleep 2147483647`},
					"has_healthcheck":  true,
					"healthcheck_test": `CMD-SHELL psql "$DATABASE_URL" -tAc 'SELECT 1'`,
				},
				dependsOn: []string{"e1/container/demo/db/1"},
			},
		}
	}
	h := newL4FixtureWith(t, func(lab string) { pgDataDirFixture(t, lab, false, "prod-secret-not-in-backup") }, nodes, []string{"data"})

	run := h.runDrill(t, 4)
	transcript, _ := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if run.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s\n%s", run.Status, run.FailureKind, run.Summary, transcript)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	relaxed, _ := metrics["db_auth_relaxed"].([]any)
	if len(relaxed) != 1 || relaxed[0] != "db" {
		t.Errorf("db_auth_relaxed = %v; want [db] (the app container must keep its own auth)", metrics["db_auth_relaxed"])
	}
	if left, err := docker.RemoveDrillObjects(context.Background(), 0); err != nil || left != 0 {
		t.Errorf("leak check: %d drill objects remained (%v)", left, err)
	}
}

func TestAmcheckCommand(t *testing.T) {
	want := []string{"pg_amcheck", "-U", "demo", "--all", "--install-missing"}
	if got := amcheckCommand("demo"); !equalSlices(got, want) {
		t.Errorf("amcheckCommand = %v; want %v", got, want)
	}
}

func TestAmcheckVerdict(t *testing.T) {
	cases := []struct {
		code int
		err  error
		want string
	}{
		{0, nil, "passed"},
		{2, nil, "corrupt"},
		{1, nil, "skipped"},   // could not run its checks
		{127, nil, "skipped"}, // binary vanished between probe and run
		{-1, context.Canceled, "skipped"},
	}
	for _, c := range cases {
		if got := amcheckVerdict(c.code, c.err); got != c.want {
			t.Errorf("amcheckVerdict(%d, %v) = %s; want %s", c.code, c.err, got, c.want)
		}
	}
}
