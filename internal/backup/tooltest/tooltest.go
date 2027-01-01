// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package tooltest is the contract every backup.Tool is held to, run
// against a real repository the tool's own test package has made.
package tooltest

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
)

// Fixture is a repository holding two snapshots of Dir, made in that
// order: the first with only a.txt, the second with a.txt (changed),
// sub/b.bin and db.sql.
type Fixture struct {
	Repo backup.Repo
	Dir  string // the backed-up directory, absolute
}

// Files writes the tree for the first and second snapshot.
func WriteFirst(t *testing.T, dir string) {
	t.Helper()
	must(t, os.MkdirAll(dir, 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\n"), 0o644))
}

func WriteSecond(t *testing.T, dir string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello\nagain\n"), 0o644))
	must(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "sub", "b.bin"), bytes.Repeat([]byte{7}, 20000), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "db.sql"), []byte("-- PostgreSQL database dump\n"), 0o644))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Run holds tool to the contract.
func Run(t *testing.T, tool backup.Tool, fx Fixture) {
	ctx := context.Background()

	snaps, err := tool.Snapshots(ctx, fx.Repo)
	if err != nil {
		t.Fatalf("Snapshots: %v", err)
	}
	if len(snaps) != 2 {
		t.Fatalf("Snapshots = %d; want 2", len(snaps))
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].Time.Before(snaps[j].Time) })
	newest := snaps[1]
	if len(newest.Paths) != 1 || newest.Paths[0] != fx.Dir {
		t.Errorf("Paths = %v; want [%s]", newest.Paths, fx.Dir)
	}
	if newest.Time.IsZero() || newest.ShortID == "" || newest.ID == "" {
		t.Errorf("snapshot missing time or ids: %+v", newest)
	}

	if _, err := tool.Stats(ctx, fx.Repo); err != nil {
		t.Errorf("Stats: %v", err)
	}
	if res, err := tool.Check(ctx, fx.Repo); err != nil || res.Verified < 2 || res.Units == "" {
		t.Errorf("Check: %v, went through %d %q; want both snapshots\n%s", err, res.Verified, res.Units, res.Output)
	}

	entries, err := tool.Ls(ctx, fx.Repo, newest.ID, 100)
	if err != nil {
		t.Fatalf("Ls: %v", err)
	}
	got := map[string]int64{}
	for _, e := range entries {
		if e.Type != "file" {
			t.Errorf("Ls returned a %s: %s", e.Type, e.Path)
		}
		got[e.Path] = e.Size
	}
	want := map[string]int64{fx.Dir + "/a.txt": 12, fx.Dir + "/sub/b.bin": 20000, fx.Dir + "/db.sql": 28}
	for p, size := range want {
		if got[p] != size {
			t.Errorf("Ls: %s size %d; want %d (all: %v)", p, got[p], size, got)
		}
	}

	head, err := tool.DumpHead(ctx, fx.Repo, newest.ID, fx.Dir+"/db.sql", 5)
	if err != nil || string(head) != "-- Po" {
		t.Errorf("DumpHead file = %q, %v", head, err)
	}

	// A path the snapshot lacks is told apart from other failures.
	for _, lacking := range []string{"/missing", "/missing/file"} {
		missing, end, err := tool.DumpStream(ctx, fx.Repo, newest.ID, fx.Dir+lacking)
		if err == nil {
			content, _ := io.ReadAll(missing)
			missing.Close()
			if err = end(); len(content) > 0 {
				t.Errorf("DumpStream of %s = %q; want nothing", lacking, content)
			}
		}
		if !errors.Is(err, backup.ErrNotInSnapshot) {
			t.Errorf("DumpStream of %s: %v; want ErrNotInSnapshot", lacking, err)
		}
	}
	if missing, end, err := tool.DumpStream(ctx, fx.Repo, "0123456789abcdef", fx.Dir+"/a.txt"); err == nil {
		_, _ = io.Copy(io.Discard, missing)
		missing.Close()
		if err = end(); err == nil || errors.Is(err, backup.ErrNotInSnapshot) {
			t.Errorf("DumpStream of an unknown snapshot: %v; want another error", err)
		}
	} else if errors.Is(err, backup.ErrNotInSnapshot) {
		t.Errorf("DumpStream of an unknown snapshot: %v; want another error", err)
	}

	// A directory dumps as a tar named without the leading slash.
	stream, wait, err := tool.DumpStream(ctx, fx.Repo, newest.ID, fx.Dir+"/sub")
	if err != nil {
		t.Fatalf("DumpStream dir: %v", err)
	}
	names := map[string]int64{}
	tr := tar.NewReader(stream)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		names[filepath.Clean(hdr.Name)] = hdr.Size
	}
	stream.Close()
	if err := wait(); err != nil {
		t.Errorf("DumpStream wait: %v", err)
	}
	if names[fx.Dir[1:]+"/sub/b.bin"] != 20000 {
		t.Errorf("tar entries = %v; want %s/sub/b.bin", names, fx.Dir[1:])
	}

	target := t.TempDir()
	sum, err := tool.Restore(ctx, fx.Repo, newest.ID, []string{fx.Dir + "/a.txt", fx.Dir + "/sub/b.bin"}, target)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if sum.FilesRestored != 2 || sum.BytesRestored != 20012 {
		t.Errorf("Restore summary = %+v; want 2 files, 20012 bytes", sum)
	}
	if b, _ := os.ReadFile(filepath.Join(target, fx.Dir, "a.txt")); string(b) != "hello\nagain\n" {
		t.Errorf("restored a.txt = %q", b)
	}

	wrong := fx.Repo
	wrong.Password = "not-the-password"
	if _, err := tool.Snapshots(ctx, wrong); err == nil {
		t.Error("Snapshots with a wrong password succeeded")
	}
}
