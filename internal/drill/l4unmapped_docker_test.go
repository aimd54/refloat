// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/store"
)

// requireUnmappedFailure checks a drill that failed before the stack started,
// because no mapping covers the data directory of a server, and that the
// closure report has the blocker. source is the host path of the directory.
func requireUnmappedFailure(t *testing.T, run *store.DrillRun, server, dir, source string) {
	t.Helper()
	transcript := bundleText(t, run, "transcript.jsonl")
	if run.Status != "failed" || run.FailureKind != FailSnapshotMissing {
		t.Fatalf("L4 = %s (%s): %s; want %s\n%s", run.Status, run.FailureKind, run.Summary, FailSnapshotMissing, transcript)
	}
	for _, want := range []string{server + ": no backup mapping covers", dir, "back up " + source} {
		if !strings.Contains(run.Summary, want) {
			t.Errorf("summary %q lacks %q", run.Summary, want)
		}
	}
	if strings.Contains(transcript, `"step":"boot:`) {
		t.Errorf("the stack was started:\n%s", transcript)
	}
	var report closure.Report
	if err := json.Unmarshal([]byte(bundleText(t, run, "closure.json")), &report); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(report.Findings, func(f closure.Finding) bool {
		return f.Severity == closure.SeverityBlocker && f.Subject == server+" "+dir
	}) {
		t.Errorf("no blocker for %s in %+v", dir, report.Findings)
	}
}

// writeLab creates the directories of the lab, each with a file in it, so
// that a mapped one can be restored.
func writeLab(t *testing.T, lab string, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(lab, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(lab, dir, "note.txt"), []byte("note\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestL4UnmappedPostgresData: a server whose data directory no mapping covers
// needs a dump of its own. A server with its data on no volume does not.
func TestL4UnmappedPostgresData(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	img := pgDataTestImages[0]
	unmapped := map[string]string{img.volume: "own", "/conf": "conf"}
	for _, c := range []struct {
		name   string
		mounts map[string]string
		dump   bool
		second bool   // another server beside db, with its own unmapped directory
		lost   string // the server that fails the drill
		rows   string // what the restored table must hold
	}{
		{name: "no dump", mounts: unmapped, lost: "db"},
		{name: "dump", mounts: unmapped, dump: true, rows: "= 3"},
		{name: "dump of another server", mounts: unmapped, dump: true, second: true, lost: "db2"},
		{name: "no volume", mounts: map[string]string{"/conf": "conf"}, rows: "= 0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var source string
			h := newL4FixtureWith(t, func(lab string) {
				writeLab(t, lab, "own", "conf")
				source = filepath.Join(lab, "own")
				if c.dump {
					if err := os.WriteFile(filepath.Join(lab, "conf", "app.sql"), []byte(fixtureDump), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}, func(lab string) []l4Node {
				nodes := pgDataStack(lab, img.image, img.digest, nil, c.mounts)
				if c.second {
					other := pgDataStack(lab, img.image, img.digest, nil, map[string]string{img.volume: "own"})[0]
					other.key = "e1/container/demo/db2/1"
					other.attrs["name"], other.attrs["compose_service"] = "demo-db2-1", "db2"
					nodes = append(nodes, other)
				}
				return nodes
			}, []string{"conf"})
			if c.rows != "" {
				h.engine.SetProbes(probeLibForTest(t, "postgres*", c.rows))
			}
			run := h.runDrill(t, 4)
			defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
			if c.lost != "" {
				requireUnmappedFailure(t, &run, c.lost, img.volume, source)
				return
			}
			transcript := bundleText(t, &run, "transcript.jsonl")
			if run.Status != "passed" || !strings.Contains(transcript, `"step":"check:items-present"`) {
				t.Fatalf("L4 = %s (%s): %s; want a pass with %s rows\n%s", run.Status, run.FailureKind, run.Summary, c.rows, transcript)
			}
		})
	}
}

// TestL4UnmappedMySQLData: the same without a dump, for the usual directory
// and one that a restored option file sets.
func TestL4UnmappedMySQLData(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	for _, s := range mysqlDrillServers {
		for _, c := range []struct{ name, dir, conf string }{
			{"usual directory", "/var/lib/mysql", "[mysqld]\n"},
			{"option file", "/data", "[mysqld]\ndatadir=/data\n"},
		} {
			t.Run(s.name+"/"+c.name, func(t *testing.T) {
				var source string
				h := newL4FixtureWith(t, func(lab string) {
					writeLab(t, lab, "own", "conf")
					source = filepath.Join(lab, "own")
					if err := os.WriteFile(filepath.Join(lab, "conf", "server.cnf"), []byte(c.conf), 0o644); err != nil {
						t.Fatal(err)
					}
				}, func(lab string) []l4Node {
					return s.creatingStack(lab, nil, map[string]string{c.dir: "own", "/etc/mysql/conf.d": "conf"})
				}, []string{"conf"})
				run := h.runDrill(t, 4)
				defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
				if run.Status == "passed" {
					t.Logf("the app found: %s", bundleText(t, &run, "logs-app.txt"))
				}
				requireUnmappedFailure(t, &run, "db", c.dir, source)
			})
		}
	}
}
