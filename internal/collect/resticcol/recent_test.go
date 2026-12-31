// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package resticcol

import (
	"fmt"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
)

func TestRecentKeepsTheNewestOfEveryPathSet(t *testing.T) {
	var snaps []backup.Snapshot // newest first
	add := func(n int, paths ...string) {
		for range n {
			snaps = append(snaps, backup.Snapshot{ID: fmt.Sprint(len(snaps)), Paths: paths})
		}
	}
	add(maxSnapshotEntities+10, "/srv/busy")
	add(2, "/srv/a", "/srv/b") // the first of these is snapshot 40
	add(1, "/srv/b", "/srv/a")
	add(1, "/srv/busy")
	add(1, "/srv/a") // snapshot 44
	got := recent(snaps)
	if len(got) != maxSnapshotEntities+2 {
		t.Fatalf("recent kept %d snapshots; want %d", len(got), maxSnapshotEntities+2)
	}
	if a, b := got[maxSnapshotEntities].ID, got[maxSnapshotEntities+1].ID; a != "40" || b != "44" {
		t.Errorf("beyond the newest %d it kept %s and %s; want 40 and 44", maxSnapshotEntities, a, b)
	}

	snaps = nil
	for i := range maxPathSets + 50 {
		add(1, fmt.Sprintf("/srv/%d", i))
	}
	if n := len(recent(snaps)); n != maxPathSets {
		t.Errorf("recent kept %d snapshots of as many paths; want %d", n, maxPathSets)
	}
}
