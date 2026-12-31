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

	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/secret"
)

// pgDataTestImages keep their data in different places by default:
// /var/lib/postgresql/data, and /var/lib/postgresql/18/docker.
var pgDataTestImages = []struct{ name, image, digest, volume string }{
	{"postgres16", "postgres:16-alpine", DefaultPostgresImage, "/var/lib/postgresql/data"},
	{"postgres18", "postgres:18-alpine3.22", "postgres@sha256:270579ee277a572fa8cfdbaec0e1ff588bb7247da92d25165c7237c483e565d9", "/var/lib/postgresql"},
}

// pgDataStack is a postgres server with extra environment and host
// directories (relative to the lab) by mount point, beside an app that
// creates its tables where they are missing, as many do at their first start.
func pgDataStack(lab, image, digest string, env []string, mounts map[string]string) []l4Node {
	var observed []map[string]any
	for dest, src := range mounts {
		observed = append(observed, map[string]any{
			"type": "bind", "source": filepath.Join(lab, src), "destination": dest, "rw": true,
		})
	}
	db := l4Node{
		key: "e1/container/demo/db/1",
		attrs: map[string]any{
			"name": "demo-db-1", "image": image, "repo_digest": digest,
			"state": "running", "compose_project": "demo", "compose_service": "db",
			"env":    append([]string{"POSTGRES_DB=demoapp", "POSTGRES_PASSWORD=" + secret.Redacted, "POSTGRES_USER=demo"}, env...),
			"mounts": observed,
		},
	}
	const create = "CREATE TABLE IF NOT EXISTS items (id integer PRIMARY KEY, label text)"
	app := l4Node{
		key: "e1/container/demo/app/1",
		attrs: map[string]any{
			"name": "demo-app-1", "image": image, "repo_digest": digest,
			"state": "running", "compose_project": "demo", "compose_service": "app",
			"env":        []string{"DB_URL=postgres://demo:" + secret.Redacted + "@db/demoapp"},
			"entrypoint": []string{"/bin/sh", "-c"},
			"cmd":        []string{"until psql -d \"$DB_URL\" -c '" + create + "'; do sleep 1; done; exec sleep 2147483647"},
		},
		dependsOn: []string{db.key},
	}
	return []l4Node{db, app}
}

// TestL4FindsPostgresData drills a server whose data directory is in the
// backup, wherever the image or PGDATA puts it, and one whose backup holds no
// database, which must not pass on the empty one the image creates.
func TestL4FindsPostgresData(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	ctx := context.Background()
	// Which part of the backup is there.
	const (
		cluster = 1 << iota
		dump
	)
	for _, img := range pgDataTestImages {
		if err := docker.EnsureImage(ctx, img.digest); err != nil {
			t.Fatal(err)
		}
		// The image declares a volume of its own, which a server with its data
		// elsewhere leaves empty.
		moved := map[string]string{img.volume: "own", "/data": "pg"}
		pgdata := []string{"PGDATA=/data/data"}
		defaultMount, defaultData := map[string]string{img.volume: "pg/data"}, "pg/data"
		if img.name == "postgres18" {
			defaultMount, defaultData = map[string]string{img.volume: "pg"}, "pg/18/docker"
		}
		for _, c := range []struct {
			name   string
			env    []string
			mounts map[string]string
			mapped string
			data   string // the data directory in the lab
			backup int
			want   string // "restored", "dump" or "missing"
		}{
			{"default directory", nil, defaultMount, "pg", defaultData, cluster, "restored"},
			{"PGDATA", pgdata, moved, "pg", "pg/data", cluster, "restored"},
			{"PGDATA and a dump", pgdata, moved, "pg", "pg/data", cluster | dump, "restored"},
			{"default directory, empty", nil, defaultMount, "pg", defaultData, 0, "missing"},
			{"PGDATA, empty, and a dump", pgdata, moved, "pg", "pg/data", dump, "dump"},
			{"volume over the mapped mount", nil, map[string]string{img.volume: "own", filepath.Dir(img.volume): "pg"}, "pg", "pg/data", 0, "missing"},
		} {
			// What the backup lacks does not depend on the image's layout.
			if img.name != "postgres16" && c.backup != cluster && c.name != "default directory, empty" {
				continue
			}
			t.Run(img.name+"/"+c.name, func(t *testing.T) {
				h := newL4FixtureWith(t, func(lab string) {
					data := filepath.Join(lab, c.data)
					if err := os.MkdirAll(filepath.Join(lab, "own"), 0o755); err != nil {
						t.Fatal(err)
					}
					if c.backup&cluster != 0 {
						pgDataDirFixtureOn(t, img.digest, filepath.Join(lab, "pg"), false, "")
						if c.data != "pg/data" {
							if err := os.MkdirAll(filepath.Dir(data), 0o755); err != nil {
								t.Fatal(err)
							}
							if err := os.Rename(filepath.Join(lab, "pg", "data"), data); err != nil {
								t.Fatal(err)
							}
						}
					} else if err := os.MkdirAll(data, 0o755); err != nil {
						t.Fatal(err)
					}
					if c.backup&dump != 0 {
						if err := os.WriteFile(filepath.Join(lab, "pg", "app.sql"), []byte(fixtureDump), 0o644); err != nil {
							t.Fatal(err)
						}
					}
				}, func(lab string) []l4Node {
					return pgDataStack(lab, img.image, img.digest, c.env, c.mounts)
				}, []string{c.mapped})
				if c.want != "missing" {
					h.engine.SetProbes(probeLibForTest(t, "postgres*", "= 3"))
				}
				run := h.runDrill(t, 4)
				defer func() { _, _ = docker.RemoveDrillObjects(ctx, 0) }()
				transcript := bundleText(t, &run, "transcript.jsonl")
				var metrics map[string]any
				if err := json.Unmarshal(run.Metrics, &metrics); err != nil {
					t.Fatal(err)
				}
				if c.want == "missing" {
					if run.Status != "failed" || run.FailureKind != FailSnapshotMissing || !strings.Contains(run.Summary, "no PostgreSQL data directory") {
						t.Fatalf("L4 = %s (%s): %s; want a %s about the data directory\n%s", run.Status, run.FailureKind, run.Summary, FailSnapshotMissing, transcript)
					}
					return
				}
				if run.Status != "passed" {
					t.Fatalf("L4 = %s (%s): %s\n%s", run.Status, run.FailureKind, run.Summary, transcript)
				}
				if !strings.Contains(transcript, `"step":"check:items-present"`) {
					t.Errorf("the rows were not checked:\n%s", transcript)
				}
				consistency, loaded := "passed", ""
				if c.want == "dump" {
					consistency, loaded = "", "app.sql"
				}
				if got, _ := metrics["consistency"].(string); got != consistency {
					t.Errorf("consistency = %q; want %q\n%s", got, consistency, transcript)
				}
				if got, _ := metrics["dump_file"].(string); filepath.Base("/"+got) != filepath.Base("/"+loaded) {
					t.Errorf("dump_file = %q; want %q", got, loaded)
				}
				if relaxed, _ := metrics["db_auth_relaxed"].([]any); len(relaxed) != 1 {
					t.Errorf("db_auth_relaxed = %v; want the server", metrics["db_auth_relaxed"])
				}
				var report closure.Report
				if err := json.Unmarshal([]byte(bundleText(t, &run, "closure.json")), &report); err != nil {
					t.Fatal(err)
				}
				if n := report.Count(closure.SeverityBlocker); n != 0 {
					t.Errorf("%d blockers for a server that came back: %+v", n, report.Findings)
				}
			})
		}
	}
}
