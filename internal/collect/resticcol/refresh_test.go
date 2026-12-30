// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package resticcol

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// slowStats lists whatever ids holds, and holds Stats until released.
type slowStats struct {
	ids      []string
	inStats  chan struct{}
	released chan struct{}
}

func (l *slowStats) Snapshots(context.Context, backup.Repo) ([]backup.Snapshot, error) {
	var snaps []backup.Snapshot
	for i, id := range l.ids {
		snaps = append(snaps, backup.Snapshot{ID: id, ShortID: id, Paths: []string{"/srv/app"},
			Time: time.Date(2026, 9, 1+i, 3, 0, 0, 0, time.UTC)})
	}
	return snaps, nil
}

func (l *slowStats) Stats(context.Context, backup.Repo) (*backup.RepoStats, error) {
	l.inStats <- struct{}{}
	<-l.released
	return &backup.RepoStats{TotalSize: 4096, TotalFileCount: 7}, nil
}

// TestRefreshDuringAScan refreshes a repository while a scan that listed it
// earlier is still computing its size.
func TestRefreshDuringAScan(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	box, _, err := secret.LoadOrCreate(filepath.Join(dir, "age.key"))
	if err != nil {
		t.Fatal(err)
	}
	row, err := st.CreateBackupRepo("restic", "/backups/repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	g := graph.New(st)
	lister := &slowStats{ids: []string{"pruned", "kept"}, inStats: make(chan struct{}, 1), released: make(chan struct{}, 2)}
	col := NewWithLister(st, g, box, slog.New(slog.DiscardHandler), lister)

	inGraph := func() string {
		t.Helper()
		nodes, err := g.Nodes(store.EntityFilter{Kinds: []string{graph.KindBackupSnapshot}})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, n := range nodes {
			ids = append(ids, strings.TrimPrefix(n.NaturalKey, NaturalKey(row)+"@"))
		}
		return strings.Join(ids, " ")
	}

	// A first scan, so the repository has a known size.
	lister.released <- struct{}{}
	if _, err := col.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-lister.inStats
	if got := inGraph(); got != "kept pruned" {
		t.Fatalf("after the first scan the graph holds %q", got)
	}

	done := make(chan error, 1)
	go func() {
		_, err := col.Run(context.Background())
		done <- err
	}()
	<-lister.inStats
	lister.ids = []string{"kept", "new"}
	if err := col.Refresh(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	if got := inGraph(); got != "kept new" {
		t.Errorf("after the refresh the graph holds %q; want kept new", got)
	}
	node, err := g.NodeByKey(graph.KindBackupRepo, NaturalKey(row))
	if err != nil || node == nil {
		t.Fatalf("repository node = %v, %v", node, err)
	}
	var attrs map[string]any
	if err := json.Unmarshal(node.Attrs, &attrs); err != nil {
		t.Fatal(err)
	}
	if attrs["total_size_bytes"] != float64(4096) || attrs["total_file_count"] != float64(7) || attrs["newest_snapshot_id"] != "new" {
		t.Errorf("repository attrs after the refresh = %v; want the known size and the new snapshot", attrs)
	}

	lister.released <- struct{}{}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := inGraph(); got != "kept new" {
		t.Errorf("the scan put its older list back: the graph holds %q; want kept new", got)
	}
}
