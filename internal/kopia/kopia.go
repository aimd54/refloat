// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package kopia drives the kopia binary read-only. Each repository gets
// its own kopia configuration under ConfigDir, connected with
// --readonly (kopia then refuses any write to the storage) and
// --no-persist-credentials (the password is never written to disk; it
// is passed in the environment on every call).
package kopia

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aimd54/refloat/internal/backup"
)

// Runner runs one kopia binary.
type Runner struct {
	Bin       string // absolute path to kopia
	ConfigDir string // per-repository connection configs, cache and scratch

	mu        sync.Mutex
	connected map[string]bool
	sources   map[string]string // snapshot root object → backed-up path
}

var _ backup.Tool = (*Runner)(nil)

// ResolveBinary locates kopia: setting > REFLOAT_KOPIA_BIN > .tools/kopia > PATH.
func ResolveBinary(configured string) (string, error) {
	return backup.ResolveBinary("kopia", "REFLOAT_KOPIA_BIN", configured)
}

// Storage is where a repository lives, read from its URI:
//
//	/path or filesystem:/path      a directory
//	s3:<endpoint>/<bucket>[/<prefix>]  S3 or compatible (credentials in AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY)
//	b2:<bucket>[/<prefix>]         Backblaze B2 (credentials in B2_KEY_ID / B2_KEY)
//	rclone:<remote>:<path>         any rclone remote
type Storage struct {
	Type string
	Args []string // `kopia repository connect <Type> <Args…>`
}

// ParseURI reads a repository URI.
func ParseURI(uri string) (Storage, error) {
	switch {
	case strings.HasPrefix(uri, "/"):
		return Storage{"filesystem", []string{"--path", uri}}, nil
	case strings.HasPrefix(uri, "filesystem:"):
		p := strings.TrimPrefix(uri, "filesystem:")
		if !strings.HasPrefix(p, "/") {
			return Storage{}, fmt.Errorf("kopia filesystem repository %q: the path must be absolute", uri)
		}
		return Storage{"filesystem", []string{"--path", p}}, nil
	case strings.HasPrefix(uri, "s3:"):
		parts := strings.SplitN(strings.TrimPrefix(uri, "s3:"), "/", 3)
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return Storage{}, fmt.Errorf("kopia s3 repository %q: want s3:<endpoint>/<bucket>[/<prefix>]", uri)
		}
		args := []string{"--endpoint", parts[0], "--bucket", parts[1]}
		if len(parts) == 3 && parts[2] != "" {
			args = append(args, "--prefix", strings.TrimSuffix(parts[2], "/")+"/")
		}
		return Storage{"s3", args}, nil
	case strings.HasPrefix(uri, "b2:"):
		parts := strings.SplitN(strings.TrimPrefix(uri, "b2:"), "/", 2)
		if parts[0] == "" {
			return Storage{}, fmt.Errorf("kopia b2 repository %q: want b2:<bucket>[/<prefix>]", uri)
		}
		args := []string{"--bucket", parts[0]}
		if len(parts) == 2 && parts[1] != "" {
			args = append(args, "--prefix", strings.TrimSuffix(parts[1], "/")+"/")
		}
		return Storage{"b2", args}, nil
	case strings.HasPrefix(uri, "rclone:"):
		remote := strings.TrimPrefix(uri, "rclone:")
		if remote == "" {
			return Storage{}, fmt.Errorf("kopia rclone repository %q: want rclone:<remote>:<path>", uri)
		}
		return Storage{"rclone", []string{"--remote-path", remote}}, nil
	}
	return Storage{}, fmt.Errorf("kopia repository %q: use a path, or a filesystem, s3, b2 or rclone address", uri)
}

func (r *Runner) configFile(repo backup.Repo) string {
	sum := sha256.Sum256([]byte(repo.URI))
	return filepath.Join(r.ConfigDir, "repo-"+hex.EncodeToString(sum[:8])+".config")
}

func (r *Runner) command(ctx context.Context, repo backup.Repo, args ...string) *exec.Cmd {
	full := append([]string{"--config-file=" + r.configFile(repo)}, args...)
	cmd := exec.CommandContext(ctx, r.Bin, full...)
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"KOPIA_PASSWORD=" + repo.Password,
		"KOPIA_CHECK_FOR_UPDATES=false",
		"KOPIA_LOG_DIR=" + filepath.Join(r.ConfigDir, "logs"),
	}
	for k, v := range repo.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	return cmd
}

func (r *Runner) run(ctx context.Context, repo backup.Repo, args ...string) ([]byte, error) {
	if err := r.connect(ctx, repo); err != nil {
		return nil, err
	}
	return r.exec(ctx, repo, args...)
}

func (r *Runner) exec(ctx context.Context, repo backup.Repo, args ...string) ([]byte, error) {
	cmd := r.command(ctx, repo, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("kopia %s: %w: %s", strings.Join(args[:min(2, len(args))], " "), err, backup.Tail(strings.TrimSpace(stderr.String()), 500))
	}
	return stdout.Bytes(), nil
}

// connect opens the repository read-only, once per Runner.
func (r *Runner) connect(ctx context.Context, repo backup.Repo) error {
	r.mu.Lock()
	done := r.connected[repo.URI]
	r.mu.Unlock()
	if done {
		return nil
	}
	st, err := ParseURI(repo.URI)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(r.ConfigDir, 0o700); err != nil {
		return err
	}
	args := append([]string{"repository", "connect", st.Type}, st.Args...)
	args = append(args, "--readonly", "--no-persist-credentials",
		"--cache-directory="+filepath.Join(r.ConfigDir, "cache"))
	if _, err := r.exec(ctx, repo, args...); err != nil {
		return err
	}
	r.mu.Lock()
	if r.connected == nil {
		r.connected = map[string]bool{}
	}
	r.connected[repo.URI] = true
	r.mu.Unlock()
	return nil
}

type manifest struct {
	ID     string `json:"id"`
	Source struct {
		Host string `json:"host"`
		Path string `json:"path"`
	} `json:"source"`
	StartTime time.Time `json:"startTime"`
	RootEntry struct {
		Obj  string `json:"obj"`
		Summ struct {
			Size  int64 `json:"size"`
			Files int64 `json:"files"`
		} `json:"summ"`
	} `json:"rootEntry"`
	Tags map[string]string `json:"tags"`
}

// ParseSnapshots converts `kopia snapshot list --json --all`. A
// snapshot's ID is its root object, which every other command takes.
func ParseSnapshots(raw []byte) ([]backup.Snapshot, error) {
	var ms []manifest
	if err := json.Unmarshal(raw, &ms); err != nil {
		return nil, fmt.Errorf("parse kopia snapshot list output: %w", err)
	}
	snaps := make([]backup.Snapshot, 0, len(ms))
	for _, m := range ms {
		if m.RootEntry.Obj == "" {
			continue
		}
		short := m.ID
		if len(short) > 8 {
			short = short[:8]
		}
		var tags []string
		for k, v := range m.Tags {
			if t := strings.TrimPrefix(k, "tag:"); t != k {
				tags = append(tags, v)
			}
		}
		snaps = append(snaps, backup.Snapshot{
			ID: m.RootEntry.Obj, ShortID: short, Time: m.StartTime,
			Paths: []string{m.Source.Path}, Hostname: m.Source.Host, Tags: tags,
			Summary: &backup.SnapshotSummary{TotalFilesProcessed: m.RootEntry.Summ.Files, TotalBytesProcessed: m.RootEntry.Summ.Size},
		})
	}
	return snaps, nil
}

func (r *Runner) Snapshots(ctx context.Context, repo backup.Repo) ([]backup.Snapshot, error) {
	out, err := r.run(ctx, repo, "snapshot", "list", "--json", "--all")
	if err != nil {
		return nil, err
	}
	snaps, err := ParseSnapshots(out)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.sources == nil {
		r.sources = map[string]string{}
	}
	for _, s := range snaps {
		r.sources[s.ID] = s.Paths[0]
	}
	r.mu.Unlock()
	return snaps, nil
}

// Stats sums the newest snapshot of every backed-up path.
func (r *Runner) Stats(ctx context.Context, repo backup.Repo) (*backup.RepoStats, error) {
	snaps, err := r.Snapshots(ctx, repo)
	if err != nil {
		return nil, err
	}
	newest := map[string]backup.Snapshot{}
	for _, s := range snaps {
		key := s.Hostname + ":" + s.Paths[0]
		if cur, ok := newest[key]; !ok || s.Time.After(cur.Time) {
			newest[key] = s
		}
	}
	st := &backup.RepoStats{SnapshotsCount: len(snaps)}
	for _, s := range newest {
		st.TotalSize += s.Summary.TotalBytesProcessed
		st.TotalFileCount += s.Summary.TotalFilesProcessed
	}
	return st, nil
}

// Check verifies that every snapshot's directory structure and file
// contents are present in the repository.
func (r *Runner) Check(ctx context.Context, repo backup.Repo) (string, error) {
	if err := r.connect(ctx, repo); err != nil {
		return err.Error(), err
	}
	cmd := r.command(ctx, repo, "snapshot", "verify")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := backup.Tail(out.String(), 4000)
	if err != nil {
		return text, fmt.Errorf("kopia snapshot verify: %w", err)
	}
	return text, nil
}

// source finds the path a snapshot backed up.
func (r *Runner) source(ctx context.Context, repo backup.Repo, snapshotID string) (string, error) {
	r.mu.Lock()
	src, ok := r.sources[snapshotID]
	r.mu.Unlock()
	if ok {
		return src, nil
	}
	if _, err := r.Snapshots(ctx, repo); err != nil {
		return "", err
	}
	r.mu.Lock()
	src, ok = r.sources[snapshotID]
	r.mu.Unlock()
	if !ok {
		return "", fmt.Errorf("kopia: no snapshot with root %s", snapshotID)
	}
	return src, nil
}

// object names a path inside a snapshot as kopia takes it: root/rel.
func (r *Runner) object(ctx context.Context, repo backup.Repo, snapshotID, p string) (string, error) {
	src, err := r.source(ctx, repo, snapshotID)
	if err != nil {
		return "", err
	}
	if p == src {
		return snapshotID, nil
	}
	rel, ok := strings.CutPrefix(p, strings.TrimSuffix(src, "/")+"/")
	if !ok {
		return "", fmt.Errorf("kopia: %s is outside snapshot %s of %s", p, snapshotID, src)
	}
	return snapshotID + "/" + rel, nil
}

// `kopia ls -l -r`: mode, size, date, time, zone, object, name (a
// trailing slash marks a directory).
var lsLine = regexp.MustCompile(`^(\S+)\s+(\d+)\s+(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d \S+)\s+(\S+)\s+(.+)$`)

// ParseLs reads `kopia ls -l -r` output for a snapshot of src.
func ParseLs(out io.Reader, src string, limit int) []backup.LsEntry {
	var entries []backup.LsEntry
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() && len(entries) < limit {
		m := lsLine.FindStringSubmatch(sc.Text())
		if m == nil || strings.HasSuffix(m[5], "/") || strings.HasPrefix(m[1], "d") {
			continue
		}
		size, _ := strconv.ParseInt(m[2], 10, 64)
		mtime, _ := time.Parse("2006-01-02 15:04:05 MST", m[3])
		kind := "file"
		if strings.HasPrefix(m[1], "l") {
			kind = "symlink"
		}
		p := path.Join(src, m[5])
		entries = append(entries, backup.LsEntry{Name: path.Base(p), Type: kind, Path: p, Size: size, MTime: mtime})
	}
	return entries
}

func (r *Runner) Ls(ctx context.Context, repo backup.Repo, snapshotID string, limit int) ([]backup.LsEntry, error) {
	src, err := r.source(ctx, repo, snapshotID)
	if err != nil {
		return nil, err
	}
	out, err := r.run(ctx, repo, "ls", "-l", "-r", snapshotID)
	if err != nil {
		return nil, err
	}
	var files []backup.LsEntry
	for _, e := range ParseLs(bytes.NewReader(out), src, limit) {
		if e.Type == "file" {
			files = append(files, e)
		}
	}
	return files, nil
}

// restoreTo restores one path of a snapshot to dest.
func (r *Runner) restoreTo(ctx context.Context, repo backup.Repo, snapshotID, p, dest string) error {
	obj, err := r.object(ctx, repo, snapshotID, p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	_, err = r.run(ctx, repo, "restore", obj, dest, "--skip-owners")
	return err
}

// DumpStream restores the path into a scratch directory under ConfigDir
// and streams it from there: a file as its bytes, a directory as a tar
// named like the path without its leading slash. The scratch copy is
// removed when the stream is closed.
func (r *Runner) DumpStream(ctx context.Context, repo backup.Repo, snapshotID, p string) (io.ReadCloser, func() error, error) {
	if err := os.MkdirAll(r.ConfigDir, 0o700); err != nil {
		return nil, nil, err
	}
	scratch, err := os.MkdirTemp(r.ConfigDir, "dump-")
	if err != nil {
		return nil, nil, err
	}
	dest := filepath.Join(scratch, "x")
	if err := r.restoreTo(ctx, repo, snapshotID, p, dest); err != nil {
		os.RemoveAll(scratch)
		return nil, nil, err
	}
	info, err := os.Stat(dest)
	if err != nil {
		os.RemoveAll(scratch)
		return nil, nil, err
	}
	if !info.IsDir() {
		f, err := os.Open(dest)
		if err != nil {
			os.RemoveAll(scratch)
			return nil, nil, err
		}
		return &cleanup{ReadCloser: f, dir: scratch}, func() error { return nil }, nil
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := writeTar(pw, dest, strings.TrimPrefix(p, "/"))
		pw.CloseWithError(err)
		done <- err
	}()
	return &cleanup{ReadCloser: pr, dir: scratch}, func() error { return <-done }, nil
}

type cleanup struct {
	io.ReadCloser
	dir string
}

func (c *cleanup) Close() error {
	err := c.ReadCloser.Close()
	os.RemoveAll(c.dir)
	return err
}

// writeTar writes the tree at root as a tar whose names start with prefix.
func writeTar(w io.Writer, root, prefix string) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&fs.ModeSymlink != 0 {
			link, _ = os.Readlink(p)
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		relPath, _ := filepath.Rel(root, p)
		hdr.Name = path.Join(prefix, filepath.ToSlash(relPath))
		if d.IsDir() {
			hdr.Name += "/"
		}
		hdr.Format = tar.FormatPAX
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, f)
			f.Close()
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

func (r *Runner) DumpHead(ctx context.Context, repo backup.Repo, snapshotID, path string, n int) ([]byte, error) {
	return backup.Head(ctx, r, repo, snapshotID, path, n)
}

// Restore restores each path to target+path. Kopia checks every object
// it reads against its content hash.
func (r *Runner) Restore(ctx context.Context, repo backup.Repo, snapshotID string, includes []string, target string) (*backup.RestoreSummary, error) {
	for _, inc := range includes {
		if err := r.restoreTo(ctx, repo, snapshotID, inc, filepath.Join(target, filepath.FromSlash(inc))); err != nil {
			return nil, err
		}
	}
	return backup.Count(target, len(includes))
}
