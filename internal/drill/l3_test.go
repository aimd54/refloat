// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"os"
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
	}
	for _, c := range cases {
		if got := detectDumpFormat(c.name, c.head); got != c.want {
			t.Errorf("detectDumpFormat(%s) = %s; want %s", c.name, got, c.want)
		}
	}
}

func TestIsDumpName(t *testing.T) {
	for name, want := range map[string]bool{
		"/srv/app/backup/db.sql":      true,
		"/srv/app/backup/db.sql.gz":   true,
		"/srv/app/nightly.pgdump":     true,
		"/srv/app/db.dump":            true,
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
