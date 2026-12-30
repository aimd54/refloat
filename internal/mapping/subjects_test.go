// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package mapping

import "testing"

func TestSnapshotSubjects(t *testing.T) {
	f := newFixture(t)
	got, err := f.m.SnapshotSubjects()
	if err != nil {
		t.Fatal(err)
	}
	want := []Subject{
		{RepoID: f.repoID, Path: "/srv/immich/library"},
		{RepoID: f.repoID, Path: "/srv/immich/vaultwarden-mirror/vaultwarden"},
		{RepoID: f.repoID, Path: "/srv/vaultwarden/data"},
	}
	if len(got) != len(want) {
		t.Fatalf("SnapshotSubjects = %+v; want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("subject %d = %+v; want %+v", i, got[i], want[i])
		}
	}
}
