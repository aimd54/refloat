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

// creatingStack is stack with the server's command and host directories
// (relative to the lab) by mount point, and an app that creates its table
// where it is missing, then prints how many rows it holds.
func (s mysqlDrillServer) creatingStack(lab string, cmd []string, mounts map[string]string) []l4Node {
	nodes := s.stack(lab)
	var observed []map[string]any
	for dest, src := range mounts {
		observed = append(observed, map[string]any{
			"type": "bind", "source": filepath.Join(lab, src), "destination": dest, "rw": true,
		})
	}
	nodes[0].attrs["mounts"] = observed
	nodes[0].attrs["cmd"] = cmd
	query := strings.TrimSpace(s.client+" "+s.clientFlags) + ` -h db -uapp -p"$DB_PASSWORD" shop -Nse `
	nodes[1].attrs["cmd"] = []string{
		"until " + query + "'CREATE TABLE IF NOT EXISTS items (id INT PRIMARY KEY, name VARCHAR(20))'; do sleep 1; done; " +
			query + `"SELECT CONCAT('rows=', COUNT(*)) FROM items" && exec sleep 2147483647`,
	}
	nodes[1].attrs["env"] = []string{"DB_PASSWORD=" + secret.Redacted}
	return nodes
}

// TestL4FindsMySQLData drills servers whose data directory is in the backup,
// wherever the command line or an option file puts it, and servers whose
// backup holds no database, which must not pass on the empty one the image
// creates.
func TestL4FindsMySQLData(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	// Which part of the backup is there.
	const (
		database = 1 << iota
		dump
	)
	usual := map[string]string{"/var/lib/mysql": "data/db"}
	// The volume the image declares stays empty when the data is elsewhere.
	moved := map[string]string{"/var/lib/mysql": "own", "/data": "data"}
	byFile := map[string]string{"/var/lib/mysql": "own", "/data": "data", "/etc/mysql/conf.d": "conf"}
	flag := []string{"--datadir=/data/db"}
	for _, s := range mysqlDrillServers {
		for _, c := range []struct {
			name   string
			cmd    []string
			mounts map[string]string
			backup int
			want   string // "restored", "dump" or "missing"
		}{
			{"usual directory, empty", nil, usual, 0, "missing"},
			{"usual directory, empty, and a dump", nil, usual, dump, "dump"},
			{"flag", flag, moved, database, "restored"},
			{"flag, empty", flag, moved, 0, "missing"},
			{"flag, empty, and a dump", flag, moved, dump, "dump"},
			{"option file and a dump", nil, byFile, database | dump, "restored"},
			{"option file, empty", nil, byFile, 0, "missing"},
			{"volume over the mapped mount", flag, map[string]string{"/data": "data", "/data/db": "own"}, 0, "missing"},
		} {
			t.Run(s.name+"/"+c.name, func(t *testing.T) {
				h := newL4FixtureWith(t, func(lab string) {
					for _, dir := range []string{"own", "conf"} {
						if err := os.MkdirAll(filepath.Join(lab, dir), 0o755); err != nil {
							t.Fatal(err)
						}
					}
					conf := "[mysqld]\ndatadir=/data/db\n"
					if err := os.WriteFile(filepath.Join(lab, "conf", "server.cnf"), []byte(conf), 0o644); err != nil {
						t.Fatal(err)
					}
					data := filepath.Join(lab, "data")
					if c.backup&database != 0 {
						s.production(t, lab, "")
						if err := os.Rename(data, filepath.Join(lab, "db")); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(data, 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.Rename(filepath.Join(lab, "db"), filepath.Join(data, "db")); err != nil {
							t.Fatal(err)
						}
					} else if err := os.MkdirAll(filepath.Join(data, "db"), 0o755); err != nil {
						t.Fatal(err)
					}
					if c.backup&dump != 0 {
						s.production(t, lab, "shop")
						if err := os.Rename(filepath.Join(lab, "dumps", "shop.sql"), filepath.Join(data, "shop.sql")); err != nil {
							t.Fatal(err)
						}
					}
				}, func(lab string) []l4Node { return s.creatingStack(lab, c.cmd, c.mounts) }, []string{"data", "conf"})
				run := h.runDrill(t, 4)
				defer func() { _, _ = docker.RemoveDrillObjects(context.Background(), 0) }()
				if c.want == "missing" {
					if run.Status != "failed" || run.FailureKind != FailSnapshotMissing || !strings.Contains(run.Summary, "data directory") {
						t.Fatalf("L4 = %s (%s): %s; want a %s about the data directory\n%s", run.Status, run.FailureKind, run.Summary,
							FailSnapshotMissing, bundleText(t, &run, "transcript.jsonl"))
					}
					return
				}
				metrics := requireMySQLDrillPassed(t, docker, &run)
				loaded := ""
				if c.want == "dump" {
					loaded = "shop.sql"
				}
				if got, _ := metrics["dump_file"].(string); filepath.Base("/"+got) != filepath.Base("/"+loaded) {
					t.Errorf("dump_file = %q; want %q", got, loaded)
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
