// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/aimd54/refloat/internal/store"
)

func TestWorkspaceCloseRemovesEverything(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	ws, err := openWorkspace(slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"refloat.db", "age.key"} {
		if _, err := os.Stat(filepath.Join(ws.dir, name)); err != nil {
			t.Fatalf("workspace is missing %s: %v", name, err)
		}
	}
	if err := ws.close(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ws.dir); !os.IsNotExist(err) {
		t.Fatalf("workspace %s still exists after close (stat err %v)", ws.dir, err)
	}
}

func TestWorkspaceKeepDropsCredentials(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	ws, err := openWorkspace(slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.putSecret("repo.r1.password", "hunter2"); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"restic-cache", "borg", "kopia"} {
		if err := os.MkdirAll(filepath.Join(ws.dir, tool, "abc"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.close(true); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"age.key", "restic-cache", "borg", "kopia"} {
		if _, err := os.Stat(filepath.Join(ws.dir, gone)); !os.IsNotExist(err) {
			t.Errorf("kept workspace still has %s (stat err %v)", gone, err)
		}
	}
	st, err := store.Open(filepath.Join(ws.dir, "refloat.db"))
	if err != nil {
		t.Fatalf("kept store does not open: %v", err)
	}
	defer st.Close()
	keys, err := st.SecretKeys()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Errorf("kept workspace still holds secrets %v", keys)
	}
}

// testWorkspace opens a workspace under a per-test TMPDIR and deletes
// it when the test ends.
func testWorkspace(t *testing.T) *workspace {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	ws, err := openWorkspace(slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.close(false) })
	return ws
}
