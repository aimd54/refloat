// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package resticcol

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// TestUnfinishedBackup: what a tool saved of an interrupted backup is no
// snapshot to restore from, and the repository's status tells about it.
func TestUnfinishedBackup(t *testing.T) {
	for _, kind := range []string{backup.KindBorg, backup.KindKopia} {
		t.Run(kind, func(t *testing.T) {
			e := newStatusEnv(t)
			tool := tools.New(e.st, e.dir)
			if _, err := tool.Open(kind); err != nil {
				t.Skipf("%s unavailable (run `make tools`): %v", kind, err)
			}
			bin, err := backup.ResolveBinary(kind, "", "")
			if err != nil {
				t.Skip(err)
			}
			uri, data := filepath.Join(e.dir, "repo"), t.TempDir()
			env, create, snapshot := toolCommands(kind, t.TempDir(), uri, data)
			run := func(args ...string) {
				t.Helper()
				cmd := exec.Command(bin, args...)
				cmd.Env = env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s %v: %v\n%s", kind, args, err, out)
				}
			}
			write := func(name string) {
				t.Helper()
				content := make([]byte, 2<<20)
				_, _ = rand.NewChaCha8([32]byte([]byte("0123456789abcdef0123456789abcde" + name[:1]))).Read(content)
				if err := os.WriteFile(filepath.Join(data, name), content, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			unfinished := func() {
				t.Helper()
				if kind == backup.KindKopia {
					run(append(snapshot[0], "--upload-limit-mb=1", "--parallel=1")...)
					return
				}
				// borg tells a checkpoint from an archive by its name alone.
				run("create", uri+"::part", data)
				run("rename", uri+"::part", "one.checkpoint")
			}
			for _, args := range create {
				run(args...)
			}
			repo := e.add(t, kind, uri, testPassword)
			g := graph.New(e.st)
			// check collects, and returns the time of the newest snapshot.
			check := func(step string, snapshots, unfinished int) string {
				t.Helper()
				if _, err := New(e.st, g, e.box, tool.Lister, slog.New(slog.DiscardHandler)).Run(context.Background()); err != nil {
					t.Fatal(err)
				}
				if got := e.status(t, repo); !got.OK || got.Snapshots != snapshots || got.Unfinished != unfinished {
					t.Errorf("%s: status %+v; want %d snapshots and %d unfinished", step, got, snapshots, unfinished)
				}
				nodes, err := g.Nodes(store.EntityFilter{Kinds: []string{graph.KindBackupSnapshot}})
				if err != nil || len(nodes) != snapshots {
					t.Errorf("%s: %d snapshots to restore from, %v; want %d", step, len(nodes), err, snapshots)
				}
				node, err := g.NodeByKey(graph.KindBackupRepo, NaturalKey(repo))
				if err != nil || node == nil {
					t.Fatalf("%s: repository node %v, %v", step, node, err)
				}
				var attrs struct {
					Newest string `json:"newest_snapshot_time"`
				}
				if err := json.Unmarshal(node.Attrs, &attrs); err != nil {
					t.Fatal(err)
				}
				return attrs.Newest
			}

			write("a")
			write("b")
			unfinished()
			if at := check("only an unfinished backup", 0, 1); at != "" {
				t.Errorf("newest snapshot at %s; want none", at)
			}
			if kind == backup.KindBorg {
				time.Sleep(1100 * time.Millisecond)
			}
			run(snapshot[0]...)
			full := check("a full backup", 1, 0)
			if kind == backup.KindBorg {
				run("delete", uri+"::one.checkpoint")
				time.Sleep(1100 * time.Millisecond) // borg's archive times have one-second steps
			}
			write("c")
			write("d")
			unfinished()
			if at := check("an unfinished backup after a full one", 1, 1); at != full || full == "" {
				t.Errorf("newest snapshot at %q; want the full one, %q", at, full)
			}
		})
	}
}
