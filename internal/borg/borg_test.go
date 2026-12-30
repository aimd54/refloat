// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package borg

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tooltest"
)

// Recorded from `borg info --json --last 2` (borg 1.2), trimmed.
const infoGolden = `{"archives": [{
  "command_line": ["/usr/bin/borg", "create", "--compression", "lz4", "/srv/backup/borg::photos-2026-07-12", "/srv/photos/library", "/srv/photos/config/"],
  "hostname": "lab-host", "id": "c5638b52651b936be9a450542e2f10a418d5e7885702b3c881d6ed94278cf47b",
  "name": "photos-2026-07-12", "start": "2026-07-12T03:00:01.000000",
  "stats": {"compressed_size": 20163, "deduplicated_size": 1153, "nfiles": 3, "original_size": 20034}
}]}`

func TestParseInfoContract(t *testing.T) {
	snaps, err := ParseInfo([]byte(infoGolden))
	if err != nil || len(snaps) != 1 {
		t.Fatalf("ParseInfo = %v, %v", snaps, err)
	}
	s := snaps[0]
	if s.ID != "photos-2026-07-12" || s.ShortID != "c5638b52" || s.Hostname != "lab-host" {
		t.Errorf("ids = %q %q %q", s.ID, s.ShortID, s.Hostname)
	}
	// Options before REPO::ARCHIVE are skipped; paths after it are kept, cleaned.
	if len(s.Paths) != 2 || s.Paths[0] != "/srv/photos/library" || s.Paths[1] != "/srv/photos/config" {
		t.Errorf("paths = %v", s.Paths)
	}
	want := time.Date(2026, 7, 12, 3, 0, 1, 0, time.Local)
	if !s.Time.Equal(want) {
		t.Errorf("time = %v; want %v (local, as borg prints it)", s.Time, want)
	}
	if s.Summary.TotalBytesProcessed != 20034 || s.Summary.TotalFilesProcessed != 3 {
		t.Errorf("summary = %+v", s.Summary)
	}
}

// TestContract runs against a real borg, when one is installed.
func TestContract(t *testing.T) {
	bin, err := ResolveBinary("")
	if err != nil {
		t.Skip("borg not installed:", err)
	}
	dir := t.TempDir()
	base := filepath.Join(dir, "base")
	repo := backup.Repo{URI: filepath.Join(dir, "repo"), Password: "contract-pass"}
	src := filepath.Join(dir, "srv", "app")
	borg := func(args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "BORG_PASSPHRASE="+repo.Password, "BORG_BASE_DIR="+base)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("borg %v: %v\n%s", args, err, out)
		}
	}
	borg("init", "--encryption=repokey", repo.URI)
	tooltest.WriteFirst(t, src)
	borg("create", repo.URI+"::first", src)
	time.Sleep(1100 * time.Millisecond) // borg's archive times have one-second steps
	tooltest.WriteSecond(t, src)
	borg("create", repo.URI+"::second", src)

	tooltest.Run(t, &Runner{Bin: bin, BaseDir: base}, tooltest.Fixture{Repo: repo, Dir: src})
}
