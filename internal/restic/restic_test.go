// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package restic

import (
	"testing"
	"time"
)

// Golden sample of `restic snapshots --json` (restic 0.19, trimmed to the
// fields the contract relies on). If a restic upgrade changes this shape,
// this test is the tripwire.
const snapshotsGolden = `[
  {
    "time": "2026-07-12T03:00:01.123456789Z",
    "tree": "aaaa",
    "paths": ["/srv/immich/library", "/srv/immich/upload"],
    "hostname": "lab-host",
    "username": "root",
    "tags": ["immich", "nightly"],
    "program_version": "restic 0.19.1",
    "summary": {
      "backup_start": "2026-07-12T03:00:01.123456789Z",
      "backup_end": "2026-07-12T03:04:11.98765Z",
      "files_new": 120,
      "files_changed": 8,
      "files_unmodified": 41022,
      "total_files_processed": 41150,
      "total_bytes_processed": 152000000000
    },
    "id": "d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2",
    "short_id": "d1e2f3a4"
  },
  {
    "time": "2026-07-11T03:00:02Z",
    "tree": "bbbb",
    "paths": ["/srv/immich/library", "/srv/immich/upload"],
    "hostname": "lab-host",
    "username": "root",
    "tags": ["immich", "nightly"],
    "id": "e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3",
    "short_id": "e2f3a4b5"
  }
]`

func TestParseSnapshotsContract(t *testing.T) {
	snaps, err := ParseSnapshots([]byte(snapshotsGolden))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(snaps) != 2 {
		t.Fatalf("got %d snapshots; want 2", len(snaps))
	}
	s := snaps[0]
	if s.ShortID != "d1e2f3a4" {
		t.Errorf("short_id = %q", s.ShortID)
	}
	if len(s.Paths) != 2 || s.Paths[0] != "/srv/immich/library" {
		t.Errorf("paths = %v", s.Paths)
	}
	if len(s.Tags) != 2 || s.Tags[0] != "immich" {
		t.Errorf("tags = %v", s.Tags)
	}
	if s.Summary == nil || s.Summary.TotalBytesProcessed != 152000000000 {
		t.Errorf("summary = %+v", s.Summary)
	}
	want := time.Date(2026, 7, 12, 3, 0, 1, 123456789, time.UTC)
	if !s.Time.UTC().Equal(want) {
		t.Errorf("time = %s; want %s", s.Time.UTC(), want)
	}
	// Older snapshots without summary must not break parsing.
	if snaps[1].Summary != nil {
		t.Errorf("second snapshot summary should be nil")
	}
}

func TestParseSnapshotsRejectsGarbage(t *testing.T) {
	if _, err := ParseSnapshots([]byte(`{"not":"an array"}`)); err == nil {
		t.Fatal("expected error for non-array payload")
	}
}
