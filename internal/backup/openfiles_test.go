// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(dir, "data", "aa"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"data/aa/one", "data/aa/two", "data/aa/two.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := func(rel string) bool {
		return strings.HasPrefix(rel, "data/") && !strings.HasSuffix(rel, ".tmp")
	}
	link := dir + "-link"
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{dir, link} {
		if n, err := OpenFiles(context.Background(), root, want); n != 2 || err != nil {
			t.Errorf("OpenFiles(%s) = %d, %v; want 2 files", root, n, err)
		}
	}
	if n, err := OpenFiles(context.Background(), dir+"-gone", want); n != 0 || err != nil {
		t.Errorf("OpenFiles on a missing folder = %d, %v; want none", n, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := OpenFiles(ctx, dir, want); !errors.Is(err, context.Canceled) {
		t.Errorf("OpenFiles after a cancel = %v", err)
	}

	if os.Getuid() == 0 {
		t.Skip("root reads every file whatever its mode")
	}
	if err := os.Chmod(filepath.Join(dir, "data/aa/two.tmp"), 0); err != nil {
		t.Fatal(err)
	}
	if n, err := OpenFiles(context.Background(), dir, want); n != 2 || err != nil {
		t.Errorf("OpenFiles beside an unreadable file it does not want = %d, %v", n, err)
	}
	denied := filepath.Join(dir, "data/aa/two")
	if err := os.Chmod(denied, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFiles(context.Background(), dir, want); !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), denied) {
		t.Errorf("OpenFiles on an unreadable file = %v; want a permission error naming it", err)
	}
}
