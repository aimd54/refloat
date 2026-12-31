// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kopia

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tooltest"
)

func TestParseURI(t *testing.T) {
	cases := map[string]string{
		"/srv/backup/kopia":           "filesystem --path /srv/backup/kopia",
		"filesystem:/mnt/k":           "filesystem --path /mnt/k",
		"s3:s3.example.com/lab":       "s3 --endpoint s3.example.com --bucket lab",
		"s3:s3.example.com/lab/kopia": "s3 --endpoint s3.example.com --bucket lab --prefix kopia/",
		"b2:lab-bucket/nightly/":      "b2 --bucket lab-bucket --prefix nightly/",
		"rclone:gdrive:backups/kopia": "rclone --remote-path gdrive:backups/kopia",
	}
	for uri, want := range cases {
		st, err := ParseURI(uri)
		got := st.Type + " " + strings.Join(st.Args, " ")
		if err != nil || got != want {
			t.Errorf("ParseURI(%q) = %q, %v; want %q", uri, got, err, want)
		}
	}
	for _, bad := range []string{"", "filesystem:relative", "s3:only-endpoint", "sftp:host:/x"} {
		if _, err := ParseURI(bad); err == nil {
			t.Errorf("ParseURI(%q) accepted", bad)
		}
	}
}

// Recorded from `kopia snapshot list --json --all`, trimmed.
const listGolden = `[{"id":"90a31c3e0f6286749409daec1aa9cf2b","source":{"host":"lab-host","userName":"root","path":"/srv/photos/library"},
"startTime":"2026-07-12T03:00:01.5Z","tags":{"tag:app":"photos"},
"rootEntry":{"name":"library","type":"d","obj":"k9a0a65d98734bf892e9db6ed58e93a88","summ":{"size":20045,"files":3}}}]`

func TestParseSnapshotsContract(t *testing.T) {
	snaps, err := ParseSnapshots([]byte(listGolden))
	if err != nil || len(snaps) != 1 {
		t.Fatalf("ParseSnapshots = %v, %v", snaps, err)
	}
	s := snaps[0]
	if s.ID != "90a31c3e0f6286749409daec1aa9cf2b" || s.ShortID != "90a31c3e" || s.Paths[0] != "/srv/photos/library" {
		t.Errorf("snapshot = %+v", s)
	}
	if len(s.Tags) != 1 || s.Tags[0] != "photos" || s.Summary.TotalBytesProcessed != 20045 {
		t.Errorf("tags/summary = %v %+v", s.Tags, s.Summary)
	}
}

func TestParseLs(t *testing.T) {
	out := strings.Join([]string{
		"drwxr-xr-x        20000 2026-11-15 12:39:39 UTC kcd12ed99c454f3ed17b83444256343af  sub/",
		"-rw-r--r--        20000 2026-11-15 12:39:39 UTC 13fbb136a602a80975257d02d14bd429   sub/b.bin",
		"-rw-r--r--           17 2026-11-15 12:39:57 UTC 7b1145bd8037eea9ec4502d6f1fddb92   a file.txt",
	}, "\n")
	got := ParseLs(strings.NewReader(out), "/srv/app", 10)
	if len(got) != 2 || got[0].Path != "/srv/app/sub/b.bin" || got[1].Path != "/srv/app/a file.txt" || got[1].Size != 17 {
		t.Fatalf("ParseLs = %+v", got)
	}
}

// writer makes snapshots in a repository of its own, as a backup job would.
type writer struct {
	t    *testing.T
	bin  string
	dir  string
	repo backup.Repo
}

// newWriter creates the repository, or skips when kopia is not installed.
func newWriter(t *testing.T) *writer {
	t.Helper()
	bin, err := ResolveBinary("")
	if err != nil {
		t.Skip("kopia not installed:", err)
	}
	dir := t.TempDir()
	w := &writer{t: t, bin: bin, dir: dir, repo: backup.Repo{URI: filepath.Join(dir, "repo"), Password: "contract-pass"}}
	w.run("repository", "create", "filesystem", "--path", w.repo.URI, "--cache-directory="+filepath.Join(dir, "wcache"))
	return w
}

func (w *writer) run(args ...string) []byte {
	w.t.Helper()
	cmd := exec.Command(w.bin, append([]string{"--config-file=" + filepath.Join(w.dir, "writer.config")}, args...)...)
	cmd.Env = append(os.Environ(), "KOPIA_PASSWORD="+w.repo.Password, "KOPIA_CHECK_FOR_UPDATES=false",
		"KOPIA_LOG_DIR="+filepath.Join(w.dir, "logs"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		w.t.Fatalf("kopia %v: %v\n%s", args, err, stderr.String())
	}
	return stdout.Bytes()
}

// snapshot makes a snapshot of src and returns its manifest.
func (w *writer) snapshot(src string) manifest {
	w.t.Helper()
	var m manifest
	if err := json.Unmarshal(w.run("snapshot", "create", src, "--json"), &m); err != nil {
		w.t.Fatal(err)
	}
	return m
}

func (w *writer) runner() *Runner {
	return &Runner{Bin: w.bin, ConfigDir: filepath.Join(w.dir, "refloat")}
}

// reown snapshots src as if its entries had the attributes in attrs, by
// name, and returns the manifest. It goes through the placeholders of a
// shallow restore, which kopia snapshots as the entries they describe, so
// it can record any owner without the right to chown.
func (w *writer) reown(src string, attrs map[string]map[string]any) manifest {
	w.t.Helper()
	obj := w.snapshot(src).RootEntry.Obj
	if err := os.RemoveAll(src); err != nil {
		w.t.Fatal(err)
	}
	w.run("restore", obj, src, "--shallow=0", "--skip-owners")
	for name, set := range attrs {
		file := filepath.Join(src, name+".kopia-entry")
		if info, err := os.Stat(file); err == nil && info.IsDir() {
			if err := os.Chmod(file, 0o700); err != nil {
				w.t.Fatal(err)
			}
			file = filepath.Join(file, ".kopia-entry")
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			w.t.Fatal(err)
		}
		e := map[string]any{}
		if err := json.Unmarshal(raw, &e); err != nil {
			w.t.Fatal(err)
		}
		maps.Copy(e, set)
		if raw, err = json.Marshal(e); err != nil {
			w.t.Fatal(err)
		}
		if err := os.Chmod(file, 0o600); err != nil {
			w.t.Fatal(err)
		}
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
	return w.snapshot(src)
}

// dumpTar reads a directory's DumpStream to the end: "type mode uid:gid
// [content or link target]" by entry name.
func dumpTar(t *testing.T, r *Runner, repo backup.Repo, id, p string) map[string]string {
	t.Helper()
	stream, wait, err := r.DumpStream(context.Background(), repo, id, p)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	got := map[string]string{}
	tr := tar.NewReader(stream)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[hdr.Name] = strings.TrimSpace(fmt.Sprintf("%c %04o %d:%d %s", hdr.Typeflag, hdr.Mode, hdr.Uid, hdr.Gid, string(body)+hdr.Linkname))
	}
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	return got
}

// TestDumpKeepsOwners: the tar of a directory carries the owners and modes
// the snapshot recorded, whichever user reads it.
func TestDumpKeepsOwners(t *testing.T) {
	w := newWriter(t)
	src := filepath.Join(w.dir, "srv", "app")
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	owner := func(uid, gid int64, mode string) map[string]any {
		return map[string]any{"uid": uid, "gid": gid, "mode": mode}
	}
	write("data/x", "x")
	write("data/deep/y", "y")
	data := w.reown(filepath.Join(src, "data"), map[string]map[string]any{
		"x": owner(999, 998, "0600"), "deep": owner(70, 70, "0700"),
	})
	if err := os.RemoveAll(filepath.Join(src, "data")); err != nil {
		t.Fatal(err)
	}
	write("data/placeholder", "")
	write("closed/z", "z")
	write("with space", "s")
	write("new\nline", "n")
	write("setuid", "u")
	if err := os.Symlink("/etc/hostname", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	dir := owner(33, 34, "020000775") // setgid, as an fs.FileMode
	dir["obj"] = data.RootEntry.Obj
	id := w.reown(src, map[string]map[string]any{
		"data": dir, "closed": owner(0, 0, "0"), "with space": owner(101, 102, "0640"),
		"new\nline": owner(3000000000, 3000000001, "0644"), "setuid": owner(12, 13, "040000755"),
	}).ID

	me := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	p := src[1:] + "/"
	inner := map[string]string{
		p + "data/": "5 2775 33:34", p + "data/x": "0 0600 999:998 x",
		p + "data/deep/": "5 0700 70:70", p + "data/deep/y": "0 0644 " + me + " y",
	}
	want := map[string]string{
		p: "5 0755 " + me, p + "closed/": "5 0000 0:0", p + "closed/z": "0 0644 " + me + " z",
		p + "with space": "0 0640 101:102 s", p + "new\nline": "0 0644 3000000000:3000000001 n",
		p + "setuid": "0 4755 12:13 u", p + "link": "2 0777 " + me + " /etc/hostname",
	}
	maps.Copy(want, inner)
	r := w.runner()
	if got := dumpTar(t, r, w.repo, id, src); !maps.Equal(got, want) {
		t.Errorf("dump of the snapshot = %q\nwant %q", got, want)
	}
	if got := dumpTar(t, r, w.repo, id, src+"/data"); !maps.Equal(got, inner) {
		t.Errorf("dump of a directory inside it = %q\nwant %q", got, inner)
	}
	if head, err := r.DumpHead(context.Background(), w.repo, id, src+"/with space", 10); err != nil || string(head) != "s" {
		t.Errorf("dump of a file = %q, %v; want its bytes", head, err)
	}
	if _, _, err := r.DumpStream(context.Background(), w.repo, id, src+"/link"); err == nil {
		t.Error("dump of a symlink followed it")
	}
}

// TestDumpDirOutcome: closing the stream early stops kopia, and a directory
// kopia could not read in full never looks like a complete archive.
// TestSnapshotsSeesANewSnapshot lists right after a backup, in both index
// layouts kopia has.
func TestSnapshotsSeesANewSnapshot(t *testing.T) {
	for _, version := range []string{"1", "3"} {
		t.Run("format "+version, func(t *testing.T) {
			w := newWriter(t)
			w.repo.URI = filepath.Join(w.dir, "repo-v"+version)
			w.run("repository", "create", "filesystem", "--format-version="+version, "--path", w.repo.URI, "--cache-directory="+filepath.Join(w.dir, "wcache-v"+version))
			src := filepath.Join(w.dir, "src")
			r := w.runner()
			for i := 1; i <= 3; i++ {
				if err := os.MkdirAll(src, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(src, "a.txt"), fmt.Appendf(nil, "version %d", i), 0o644); err != nil {
					t.Fatal(err)
				}
				id := w.snapshot(src).ID
				snaps, err := r.Snapshots(context.Background(), w.repo)
				if err != nil {
					t.Fatal(err)
				}
				if len(snaps) != i || !slices.ContainsFunc(snaps, func(s backup.Snapshot) bool { return s.ID == id }) {
					t.Fatalf("after backup %d the list is %+v; want %d snapshots with %s", i, snaps, i, id)
				}
			}
		})
	}
}

func TestDumpDirOutcome(t *testing.T) {
	w := newWriter(t)
	src := filepath.Join(w.dir, "srv", "app")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, 30<<20)
	_, _ = rand.NewChaCha8([32]byte{}).Read(big)
	if err := os.WriteFile(filepath.Join(src, "big"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	id := w.snapshot(src).ID
	open := func() (io.ReadCloser, func() error) {
		t.Helper()
		stream, wait, err := w.runner().DumpStream(t.Context(), w.repo, id, src)
		if err != nil {
			t.Fatal(err)
		}
		return stream, wait
	}

	stream, wait := open()
	if _, err := io.ReadFull(stream, make([]byte, 512)); err != nil {
		t.Fatal(err)
	}
	stream.Close()
	done := make(chan error, 1)
	go func() { done <- wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a dump cut short reported success")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("kopia still runs after its stream was closed")
	}

	// Damage the largest pack, and read it without the cached copies.
	var pack string
	var size int64
	err := filepath.WalkDir(w.repo.URI, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if info, err := d.Info(); err == nil && info.Size() > size {
			pack, size = p, info.Size()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(pack, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(pack, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, size/2), size/4); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.RemoveAll(filepath.Join(w.dir, "refloat")); err != nil {
		t.Fatal(err)
	}
	stream, wait = open()
	defer stream.Close()
	if _, err := io.Copy(io.Discard, stream); err == nil || !strings.Contains(err.Error(), "kopia restore") {
		t.Errorf("reading a damaged directory = %v; want kopia's error", err)
	}
	if err := wait(); err == nil {
		t.Error("wait reported success for a damaged directory")
	}
}

// TestContract runs against a real kopia, when one is installed.
func TestContract(t *testing.T) {
	w := newWriter(t)
	src := filepath.Join(w.dir, "srv", "app")
	tooltest.WriteFirst(t, src)
	w.snapshot(src)
	tooltest.WriteSecond(t, src)
	w.snapshot(src)

	tooltest.Run(t, w.runner(), tooltest.Fixture{Repo: w.repo, Dir: src})
}

// Two repositories are read in turn by one Runner, then by a new one, as
// after a restart.
func TestTwoRepositories(t *testing.T) {
	first, second := newWriter(t), newWriter(t)
	want := map[*writer]string{}
	for i, w := range []*writer{first, second} {
		src := filepath.Join(w.dir, "src")
		if err := os.MkdirAll(src, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, "name.txt"), []byte{byte('a' + i)}, 0o644); err != nil {
			t.Fatal(err)
		}
		want[w] = w.snapshot(src).ID
	}
	config := filepath.Join(first.dir, "refloat")
	shared := filepath.Join(config, "cache")
	if err := os.MkdirAll(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r := &Runner{Bin: first.bin, ConfigDir: config}
		for _, w := range []*writer{first, second, first} {
			snaps, err := r.Snapshots(context.Background(), w.repo)
			if err != nil {
				t.Fatalf("list %s: %v", w.repo.URI, err)
			}
			if len(snaps) != 1 || snaps[0].ID != want[w] {
				t.Fatalf("snapshots of %s = %+v, want only %s", w.repo.URI, snaps, want[w])
			}
		}
	}
	if _, err := os.Stat(shared); !os.IsNotExist(err) {
		t.Errorf("the shared cache is still there: %v", err)
	}
}

func TestDropS3Keys(t *testing.T) {
	// Written by `kopia repository connect s3` 0.23.1, trimmed.
	const config = `{"storage": {"type": "s3", "config": {"bucket": "lab", "endpoint": "s3.internal",
"accessKeyID": "AKIDEXAMPLE", "secretAccessKey": "example-secret", "sessionToken": "example-token"}},
"caching": {"maxCacheSize": 1000000}, "readonly": true}`
	name := filepath.Join(t.TempDir(), "repo.config")
	if err := os.WriteFile(name, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := dropS3Keys(name); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"AKIDEXAMPLE", "example-secret", "example-token"} {
		if strings.Contains(string(raw), gone) {
			t.Errorf("the configuration still holds %s", gone)
		}
	}
	for _, kept := range []string{`"bucket":"lab"`, `"endpoint":"s3.internal"`, `"maxCacheSize":1000000`, `"readonly":true`} {
		if !strings.Contains(string(raw), kept) {
			t.Errorf("the configuration lost %s: %s", kept, raw)
		}
	}
}

// TestSnapshotsWithTheSameContents: snapshots that share a root object keep
// their own ID, time and source, and each one is read back as itself.
func TestSnapshotsWithTheSameContents(t *testing.T) {
	w := newWriter(t)
	app, other := filepath.Join(w.dir, "srv", "app"), filepath.Join(w.dir, "srv", "other")
	when := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	take := func(src, content string) manifest {
		t.Helper()
		if err := os.MkdirAll(src, 0o755); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(src, "a.txt")
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, when, when); err != nil {
			t.Fatal(err)
		}
		return w.snapshot(src)
	}
	contents := []string{"A", "longer", "A", "A"}
	made := []manifest{take(app, "A"), take(app, "longer"), take(app, "A"), take(other, "A")}
	for _, i := range []int{2, 3} {
		if made[i].RootEntry.Obj != made[0].RootEntry.Obj {
			t.Fatalf("snapshot %d has root %s, want that of snapshot 0, %s", i, made[i].RootEntry.Obj, made[0].RootEntry.Obj)
		}
	}

	r := w.runner()
	snaps, err := r.Snapshots(t.Context(), w.repo)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]backup.Snapshot{}
	for _, s := range snaps {
		byID[s.ID] = s
	}
	if len(byID) != len(made) {
		t.Errorf("%d snapshots have %d distinct IDs", len(made), len(byID))
	}
	for i, m := range made {
		s := byID[m.ID]
		if !s.Time.Equal(m.StartTime) || !slices.Equal(s.Paths, []string{m.Source.Path}) {
			t.Errorf("snapshot %d = %+v; want the time %s and the path %s", i, s, m.StartTime, m.Source.Path)
			continue
		}
		file := m.Source.Path + "/a.txt"
		if head, err := r.DumpHead(t.Context(), w.repo, m.ID, file, 10); err != nil || string(head) != contents[i] {
			t.Errorf("snapshot %d: dump of %s = %q, %v; want %q", i, file, head, err, contents[i])
		}
		if tar := dumpTar(t, r, w.repo, m.ID, m.Source.Path); !strings.HasSuffix(tar[file[1:]], " "+contents[i]) {
			t.Errorf("snapshot %d: dump of the directory = %q; want %s with %q", i, tar, file, contents[i])
		}
		if ls, err := r.Ls(t.Context(), w.repo, m.ID, 10); err != nil || len(ls) != 1 || ls[0].Path != file {
			t.Errorf("snapshot %d: Ls = %+v, %v; want %s", i, ls, err, file)
		}
		target := t.TempDir()
		if _, err := r.Restore(t.Context(), w.repo, m.ID, []string{file}, target); err != nil {
			t.Errorf("snapshot %d: Restore: %v", i, err)
		} else if got, err := os.ReadFile(filepath.Join(target, file)); err != nil || string(got) != contents[i] {
			t.Errorf("snapshot %d: restored %q, %v; want %q", i, got, err, contents[i])
		}
	}
}
