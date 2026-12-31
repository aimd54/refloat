// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/probe"
)

func TestDetectDumpFormat(t *testing.T) {
	cases := []struct {
		name string
		head []byte
		want string
	}{
		{"db.dump", []byte("PGDMP\x01"), "custom"},
		{"db.sql.gz", []byte{0x1f, 0x8b, 0x08}, "gzip"},
		{"db.sql", []byte("-- PostgreSQL database dump"), "sql"},
		{"weird.backup", []byte("SET statement_timeout"), "sql"},
		{"db.bak", []byte(gzipped(t, "-- PostgreSQL database dump")), "gzip"},
		{"db.bak", []byte(gzipped(t, "PGDMP\x01")), "gzip custom"},
		{"db.bak", pgTarHead(t, "toc.dat"), "tar"},
		{"db.bak", []byte(gzipped(t, string(pgTarHead(t, "toc.dat")))), "gzip tar"},
		{"files.bak", pgTarHead(t, "etc/app.conf"), "sql"},
	}
	for _, c := range cases {
		if got := detectDumpFormat(c.name, c.head); got != c.want {
			t.Errorf("detectDumpFormat(%s) = %s; want %s", c.name, got, c.want)
		}
	}
}

// pgTarHead is the start of a tar whose first file has the given name.
// pg_dump puts toc.dat first.
func pgTarHead(t *testing.T, first string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: first, Mode: 0o600, Size: 5, Format: tar.FormatUSTAR}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("PGDMP")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Flush(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestIsDumpName(t *testing.T) {
	for name, want := range map[string]bool{
		"/srv/app/backup/db.sql":      true,
		"/srv/app/backup/db.sql.gz":   true,
		"/srv/app/nightly.pgdump":     true,
		"/srv/app/db.dump":            true,
		"/srv/app/db.bak":             false,
		"/srv/app/photo.jpg":          false,
		"/srv/app/config.yaml":        false,
		"/srv/app/sqlite.db":          false,
		"/srv/app/notes-about-sql.md": false,
	} {
		if got := isDumpName(name); got != want {
			t.Errorf("isDumpName(%s) = %v; want %v", name, got, want)
		}
	}
}

func dockerAvailable(t *testing.T) *DockerRunner {
	t.Helper()
	runner, err := NewDockerRunner("")
	if err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := runner.cli.Ping(ctx, client.PingOptions{}); err != nil {
		runner.Close()
		t.Skipf("docker daemon unreachable: %v", err)
	}
	return runner
}

const fixtureDump = `--
-- PostgreSQL database dump (fixture)
--
CREATE TABLE items (id integer PRIMARY KEY, label text);
INSERT INTO items VALUES (1, 'anchor'), (2, 'buoy'), (3, 'keel');
CREATE TABLE crew (id integer PRIMARY KEY, name text);
INSERT INTO crew VALUES (1, 'navigator');
`

// probeLibForTest builds a library whose spec matches containers of image
// and checks the restored fixture data.
func probeLibForTest(t *testing.T, image, expect string) *probe.Library {
	t.Helper()
	dir := t.TempDir()
	spec := `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata:
  name: fixture-app
match:
  images: ["` + image + `"]
checks:
  - name: items-present
    sql: { engine: postgres, query: "SELECT count(*) FROM items", expect: "` + expect + `" }
`
	if err := os.WriteFile(dir+"/fixture.yaml", []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	lib, err := probe.LoadLibrary(dir)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func TestL3DumpRestorePasses(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newHarness(t, "correct-repo-password", map[string]string{"nightly-db.sql": fixtureDump})
	h.engine.SetProbes(probeLibForTest(t, "nginx*", "> 0"))

	run := h.runDrill(t, 3)
	if run.Status != "passed" {
		t.Fatalf("L3 = %s (%s): %s", run.Status, run.FailureKind, run.Summary)
	}
	var metrics map[string]any
	if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
		t.Fatal(err)
	}
	if metrics["dump_format"] != "sql" {
		t.Errorf("dump_format = %v", metrics["dump_format"])
	}
	if metrics["tables_found"].(float64) < 2 {
		t.Errorf("tables_found = %v; want ≥ 2", metrics["tables_found"])
	}
	if metrics["spec"] != "fixture-app" {
		t.Errorf("spec = %v", metrics["spec"])
	}
	if run.RTOms == nil || *run.RTOms == 0 {
		t.Error("no measured RTO")
	}

	transcript, err := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	text := string(transcript)
	if !strings.Contains(text, "check:items-present") {
		t.Error("transcript missing spec check step")
	}
	if strings.Contains(text, "correct-repo-password") {
		t.Fatal("transcript leaks the repo password")
	}

	// Leak check: the sandbox must be fully reclaimed.
	left, err := docker.RemoveDrillObjects(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("leak check: %d drill objects remained after L3", left)
	}
}

func TestL3SpecExpectationFailureIsProbeFailure(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newHarness(t, "correct-repo-password", map[string]string{"nightly-db.sql": fixtureDump})
	h.engine.SetProbes(probeLibForTest(t, "nginx*", "> 100")) // fixture has 3 rows

	run := h.runDrill(t, 3)
	if run.Status != "failed" || run.FailureKind != FailProbe {
		t.Fatalf("L3 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailProbe, run.Summary)
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

func TestL3GarbageDumpFailsProbes(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newHarness(t, "correct-repo-password", map[string]string{
		"broken.sql": "this is not sql at all;\nneither is this;\n",
	})
	run := h.runDrill(t, 3)
	if run.Status != "failed" || run.FailureKind != FailProbe {
		t.Fatalf("garbage dump = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailProbe, run.Summary)
	}
	_, _ = docker.RemoveDrillObjects(context.Background(), 0)
}

func TestL3WithoutDumpIsSnapshotMissing(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newHarness(t, "correct-repo-password", nil) // only .bin files
	run := h.runDrill(t, 3)
	if run.Status != "failed" || run.FailureKind != FailSnapshotMissing {
		t.Fatalf("no dump = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailSnapshotMissing, run.Summary)
	}
}

// initGateArchive packs an init script that holds the image's init phase
// open until /tmp/release exists.
func initGateArchive(t *testing.T) []byte {
	t.Helper()
	script := "until [ -e /tmp/release ]; do sleep 0.1; done\n"
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Name: "gate.sh", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(script))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(script)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestWaitPostgresReadyOutlastsInit holds the init phase open while its
// temporary server answers queries: the wait must refuse that server and
// accept the one that replaces it, even when that one is socket-only too.
func TestWaitPostgresReadyOutlastsInit(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	ctx := context.Background()
	if err := docker.EnsureImage(ctx, DefaultPostgresImage); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		name string
		cmd  []string
	}{
		{"image default", nil},
		{"socket only", []string{"postgres", "-c", "listen_addresses="}},
		{"socket only with port", []string{"postgres", "-c", "listen_addresses=", "-c", "port=5432"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			id, err := docker.CreateContainer(ctx, ContainerSpec{
				Name:  DrillPrefix + "init-" + strconv.Itoa(os.Getpid()) + "-" + strconv.Itoa(i),
				Image: DefaultPostgresImage,
				Env:   []string{"POSTGRES_USER=demo", "POSTGRES_DB=demoapp", "POSTGRES_PASSWORD=x"},
				Cmd:   c.cmd,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := docker.RemoveContainer(ctx, id); err != nil {
					t.Errorf("remove container: %v", err)
				}
			}()
			if err := docker.CopyTarTo(ctx, id, "/docker-entrypoint-initdb.d", bytes.NewReader(initGateArchive(t))); err != nil {
				t.Fatal(err)
			}
			if err := docker.StartContainer(ctx, id); err != nil {
				t.Fatal(err)
			}

			// The gate runs only once the temporary server is up with demoapp.
			answered := false
			for deadline := time.Now().Add(60 * time.Second); !answered && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
				_, code, err := docker.Exec(ctx, id, []string{"psql", "-U", "demo", "-d", "demoapp", "-tAc", "SELECT 1"}, nil, nil)
				answered = err == nil && code == 0
			}
			if !answered {
				t.Fatalf("temporary server never answered:\n%s", docker.LogsTail(ctx, id, "40"))
			}
			if err := waitPostgresReady(ctx, docker, id, "demo", "demoapp", 3*time.Second); err == nil {
				t.Fatal("reported ready while the init phase was still running")
			}

			if out, code, err := docker.Exec(ctx, id, []string{"touch", "/tmp/release"}, nil, nil); err != nil || code != 0 {
				t.Fatalf("release init: exit %d, %v (%s)", code, err, out)
			}
			if err := waitPostgresReady(ctx, docker, id, "demo", "demoapp", 60*time.Second); err != nil {
				t.Fatalf("final server: %v\n%s", err, docker.LogsTail(ctx, id, "40"))
			}
			if out, _, err := docker.Exec(ctx, id, []string{"cat", "/proc/1/comm"}, nil, nil); err != nil || strings.TrimSpace(out) != "postgres" {
				t.Errorf("process 1 after ready = %q, %v; want postgres", out, err)
			}
			if out, code, err := docker.Exec(ctx, id, []string{"psql", "-U", "demo", "-d", "demoapp", "-tAc", "SELECT 1"}, nil, nil); err != nil || code != 0 {
				t.Errorf("query after ready: exit %d, %v (%s)", code, err, out)
			}
		})
	}
}

// Invented contents of .bak files that hold no dump.
const (
	sqliteBak    = "SQLite format 3\x00\x10\x00\x01\x01"
	sqlServerBak = "TAPE\x00\x00\x03\x00\x8c\x00\x0e\x01"
	configBak    = "listen_port: 8080\n# next to the PostgreSQL database dump\n"
)

// TestFindNewestDumpBak: a .bak file counts as a dump only for what it holds,
// and only on a server that can load it.
func TestFindNewestDumpBak(t *testing.T) {
	const pg, my = "--\n-- PostgreSQL database dump\n--\n", testDump
	postgresOnly := func(engine string) bool { return engine == "postgres" }
	mysqlOnly := func(engine string) bool { return engine == "mariadb" || engine == "mysql" }
	many := []string{"old.sql=" + pg}
	for i := range maxBakReads + 5 {
		many = append(many, fmt.Sprintf("conf-%02d.bak=%s", i, configBak))
	}
	for _, c := range []struct {
		name  string
		files []string // name=content, oldest first
		loads func(string) bool
		want  string // the file chosen, "" for none
	}{
		{"postgres dump", []string{"db.bak=" + pg}, postgresOnly, "db.bak"},
		{"upper case", []string{"DB.BAK=" + pg}, postgresOnly, "DB.BAK"},
		{"custom format", []string{"db.bak=PGDMP\x01\x0f"}, postgresOnly, "db.bak"},
		{"tar format", []string{"db.bak=" + string(pgTarHead(t, "toc.dat"))}, postgresOnly, "db.bak"},
		{"compressed", []string{"db.bak=" + gzipped(t, pg)}, postgresOnly, "db.bak"},
		{"mariadb dump", []string{"db.bak=" + testSandboxLine + " \n" + my}, mysqlOnly, "db.bak"},
		{"newest dump wins", []string{"a.bak=" + pg, "b.sql=" + pg, "c.bak=" + pg}, postgresOnly, "c.bak"},
		{"newer known name wins", []string{"a.bak=" + pg, "b.sql=" + pg}, postgresOnly, "b.sql"},
		{"other files are ignored", []string{"db.sql=" + pg, "app.db.bak=" + sqliteBak, "mssql.bak=" + sqlServerBak, "conf.bak=" + configBak,
			"files.bak=" + string(pgTarHead(t, "etc/app.conf")), "zipped.bak=" + gzipped(t, configBak), "empty.bak="}, postgresOnly, "db.sql"},
		{"only other files", []string{"app.db.bak=" + sqliteBak, "mssql.bak=" + sqlServerBak, "conf.bak=" + configBak}, postgresOnly, ""},
		{"dump of another engine", []string{"db.sql=" + my, "pg.bak=" + pg}, mysqlOnly, "db.sql"},
		{"the reverse", []string{"db.sql=" + pg, "my.bak=" + my}, postgresOnly, "db.sql"},
		{"too many to read", many, postgresOnly, "old.sql"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			began := time.Now().Add(-24 * time.Hour)
			h := newL4FixtureWith(t, func(lab string) {
				if err := os.MkdirAll(filepath.Join(lab, "dumps"), 0o755); err != nil {
					t.Fatal(err)
				}
				for i, file := range c.files {
					name, content, _ := strings.Cut(file, "=")
					p := filepath.Join(lab, "dumps", name)
					if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
					at := began.Add(time.Duration(i) * time.Minute)
					if err := os.Chtimes(p, at, at); err != nil {
						t.Fatal(err)
					}
				}
			}, func(string) []l4Node { return nil }, []string{"dumps"})
			subjects, err := h.engine.confirmedSubjects(h.svcID)
			if err != nil {
				t.Fatal(err)
			}
			rec, err := newRecorder(t.TempDir(), "run-1")
			if err != nil {
				t.Fatal(err)
			}
			dump, _, err := h.engine.findNewestDump(context.Background(), subjects, &runContext{evidence: rec, tools: h.engine.tools}, c.loads)
			if c.want == "" {
				if Classify(err) != FailSnapshotMissing {
					t.Fatalf("findNewestDump() = %+v, %v; want a %s", dump, err, FailSnapshotMissing)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := filepath.Base(dump.path); got != c.want {
				t.Errorf("chose %s; want %s", got, c.want)
			}
		})
	}
}

// pgDumpsAsBak writes one real dump per format into dir as FORMAT/app.bak.
func pgDumpsAsBak(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI unavailable")
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	const script = `set -e
docker-entrypoint.sh postgres >/tmp/log 2>&1 &
n=0
until psql -h 127.0.0.1 -U postgres -c 'SELECT 1' >/dev/null 2>&1; do
  n=$((n+1)); [ $n -lt 90 ] || { tail -n 20 /tmp/log; exit 1; }; sleep 1
done
psql -q -v ON_ERROR_STOP=1 -U postgres -c "CREATE TABLE items (id integer PRIMARY KEY, label text)" -c "INSERT INTO items VALUES (1,'anchor'),(2,'buoy'),(3,'keel')"
cd /out
mkdir sql gzip custom tar gzip-custom all
pg_dump -U postgres >sql/app.bak
pg_dump -U postgres | gzip >gzip/app.bak
pg_dump -U postgres -Fc >custom/app.bak
pg_dump -U postgres -Ft >tar/app.bak
pg_dump -U postgres -Fc | gzip >gzip-custom/app.bak
pg_dumpall -U postgres >all/app.bak
chmod -R a+rwX .
`
	out, err := exec.Command("docker", "run", "--rm", "--label", DrillLabel+"=true", "-e", "POSTGRES_HOST_AUTH_METHOD=trust",
		"-v", dir+":/out", "--entrypoint", "sh", DefaultPostgresImage, "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("build the postgres dumps: %v\n%s", err, out)
	}
}

// TestL3BakDumpRestores restores each pg_dump format named .bak, beside a
// newer .bak that is no dump.
func TestL3BakDumpRestores(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	dir := t.TempDir()
	pgDumpsAsBak(t, dir)
	for name, format := range map[string]string{
		"sql": "sql", "gzip": "gzip", "custom": "custom", "tar": "tar", "gzip-custom": "gzip custom", "all": "sql",
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, name, "app.bak"))
			if err != nil {
				t.Fatal(err)
			}
			h := newL4FixtureWith(t, func(lab string) {
				if err := os.MkdirAll(filepath.Join(lab, "dumps"), 0o755); err != nil {
					t.Fatal(err)
				}
				for file, content := range map[string]string{"app.bak": string(raw), "app.db.bak": sqliteBak} {
					if err := os.WriteFile(filepath.Join(lab, "dumps", file), []byte(content), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				old := time.Now().Add(-time.Hour)
				if err := os.Chtimes(filepath.Join(lab, "dumps", "app.bak"), old, old); err != nil {
					t.Fatal(err)
				}
			}, func(string) []l4Node {
				return []l4Node{{key: "e1/container/demo/db/1", attrs: map[string]any{"name": "demo-db-1", "image": "postgres:16"}}}
			}, []string{"dumps"})
			h.engine.SetProbes(probeLibForTest(t, "postgres*", "3"))
			run := h.runDrill(t, 3)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			transcript := bundleText(t, &run, "transcript.jsonl")
			if run.Status != "passed" {
				t.Fatalf("L3 = %s (%s): %s\n%s", run.Status, run.FailureKind, run.Summary, transcript)
			}
			var metrics map[string]any
			if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
				t.Fatal(err)
			}
			if metrics["dump_format"] != format || metrics["tables_found"] != 1.0 {
				t.Errorf("metrics = %v; want format %q and 1 table", metrics, format)
			}
			if !strings.Contains(transcript, "check:items-present") {
				t.Errorf("the rows were not checked:\n%s", transcript)
			}
			if !strings.Contains(transcript, "app.db.bak") {
				t.Errorf("the ignored .bak is not on the record:\n%s", transcript)
			}
		})
	}
}
