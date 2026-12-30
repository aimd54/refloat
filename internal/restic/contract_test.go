// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package restic

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tooltest"
)

// TestContract runs against the pinned restic (`make tools`), when present.
func TestContract(t *testing.T) {
	bin, err := ResolveBinary("")
	if err != nil {
		t.Skip("restic not installed:", err)
	}
	dir := t.TempDir()
	repo := backup.Repo{URI: filepath.Join(dir, "repo"), Password: "contract-pass"}
	src := filepath.Join(dir, "srv", "app")
	restic := func(args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+repo.URI, "RESTIC_PASSWORD="+repo.Password,
			"RESTIC_CACHE_DIR="+filepath.Join(dir, "cache"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restic %v: %v\n%s", args, err, out)
		}
	}
	restic("init")
	tooltest.WriteFirst(t, src)
	restic("backup", src)
	tooltest.WriteSecond(t, src)
	restic("backup", src)

	tooltest.Run(t, &Runner{Bin: bin, CacheDir: filepath.Join(dir, "cache")}, tooltest.Fixture{Repo: repo, Dir: src})
}
