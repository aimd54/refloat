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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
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
	"github.com/aimd54/refloat/internal/secret"
)

// Runner runs one kopia binary.
type Runner struct {
	Bin       string // absolute path to kopia
	ConfigDir string // per-repository connection configs, cache and scratch

	mu        sync.Mutex
	connected map[string]bool
	roots     map[string]root // by snapshot ID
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
			return Storage{}, fmt.Errorf("kopia filesystem repository %q: the path must be absolute", secret.MaskAddress(uri))
		}
		return Storage{"filesystem", []string{"--path", p}}, nil
	case strings.HasPrefix(uri, "s3:"):
		parts := strings.SplitN(strings.TrimPrefix(uri, "s3:"), "/", 3)
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return Storage{}, fmt.Errorf("kopia s3 repository %q: want s3:<endpoint>/<bucket>[/<prefix>]", secret.MaskAddress(uri))
		}
		args := []string{"--endpoint", parts[0], "--bucket", parts[1]}
		if len(parts) == 3 && parts[2] != "" {
			args = append(args, "--prefix", strings.TrimSuffix(parts[2], "/")+"/")
		}
		return Storage{"s3", args}, nil
	case strings.HasPrefix(uri, "b2:"):
		parts := strings.SplitN(strings.TrimPrefix(uri, "b2:"), "/", 2)
		if parts[0] == "" {
			return Storage{}, fmt.Errorf("kopia b2 repository %q: want b2:<bucket>[/<prefix>]", secret.MaskAddress(uri))
		}
		args := []string{"--bucket", parts[0]}
		if len(parts) == 2 && parts[1] != "" {
			args = append(args, "--prefix", strings.TrimSuffix(parts[1], "/")+"/")
		}
		return Storage{"b2", args}, nil
	case strings.HasPrefix(uri, "rclone:"):
		remote := strings.TrimPrefix(uri, "rclone:")
		if remote == "" {
			return Storage{}, fmt.Errorf("kopia rclone repository %q: want rclone:<remote>:<path>", secret.MaskAddress(uri))
		}
		return Storage{"rclone", []string{"--remote-path", remote}}, nil
	}
	return Storage{}, fmt.Errorf("kopia repository %q: use a path, or a filesystem, s3, b2 or rclone address", secret.MaskAddress(uri))
}

// repoKey names the files kept for one repository.
func repoKey(repo backup.Repo) string {
	sum := sha256.Sum256([]byte(repo.URI))
	return hex.EncodeToString(sum[:8])
}

func (r *Runner) configFile(repo backup.Repo) string {
	return filepath.Join(r.ConfigDir, "repo-"+repoKey(repo)+".config")
}

// cacheDir belongs to one repository: kopia encrypts its cache with a key
// of the repository, and cannot read what another one left there.
func (r *Runner) cacheDir(repo backup.Repo) string {
	return filepath.Join(r.ConfigDir, "cache-"+repoKey(repo))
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
		return nil, backup.Failure(repo, "kopia "+strings.Join(args[:min(2, len(args))], " "), err, stderr.String())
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
	// A cache shared by all repositories, as versions up to 0.1.1 kept it.
	if err := os.RemoveAll(filepath.Join(r.ConfigDir, "cache")); err != nil {
		return err
	}
	args := append([]string{"repository", "connect", st.Type}, st.Args...)
	args = append(args, "--readonly", "--no-persist-credentials", "--max-list-cache-duration=0s",
		"--cache-directory="+r.cacheDir(repo),
		// A restore reads each file once: only its folders and the index
		// are worth keeping. A size of 0 would turn these caches off too.
		"--content-cache-size-mb=1", "--content-cache-size-limit-mb=1")
	if _, err := r.exec(ctx, repo, args...); err != nil {
		return err
	}
	if st.Type == "s3" {
		if err := dropS3Keys(r.configFile(repo)); err != nil {
			return err
		}
	}
	r.mu.Lock()
	if r.connected == nil {
		r.connected = map[string]bool{}
	}
	r.connected[repo.URI] = true
	r.mu.Unlock()
	return nil
}

// dropS3Keys empties the S3 credentials that "kopia repository connect"
// writes to its configuration, whatever --no-persist-credentials says. kopia
// then takes them from the environment of each command.
func dropS3Keys(name string) error {
	raw, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	var cfg, storage, s3 map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("parse the kopia configuration: %w", err)
	}
	if err := json.Unmarshal(cfg["storage"], &storage); err != nil {
		return fmt.Errorf("parse the storage of the kopia configuration: %w", err)
	}
	if err := json.Unmarshal(storage["config"], &s3); err != nil {
		return fmt.Errorf("parse the S3 storage of the kopia configuration: %w", err)
	}
	for _, key := range []string{"accessKeyID", "secretAccessKey", "sessionToken"} {
		s3[key] = json.RawMessage(`""`)
	}
	if storage["config"], err = json.Marshal(s3); err != nil {
		return err
	}
	if cfg["storage"], err = json.Marshal(storage); err != nil {
		return err
	}
	if raw, err = json.Marshal(cfg); err != nil {
		return err
	}
	return os.WriteFile(name, raw, 0o600)
}

// entry is one entry of a kopia directory object. Mode holds the bits of
// an fs.FileMode in octal, and is absent when they are all zero.
type entry struct {
	Name  string    `json:"name"`
	Type  string    `json:"type"` // d, f or s
	Mode  string    `json:"mode"`
	MTime time.Time `json:"mtime"`
	UID   int       `json:"uid"`
	GID   int       `json:"gid"`
}

// root is what a snapshot recorded of the path it backed up.
type root struct {
	obj   string
	path  string
	entry entry
}

type manifest struct {
	ID     string `json:"id"`
	Source struct {
		Host string `json:"host"`
		Path string `json:"path"`
	} `json:"source"`
	StartTime  time.Time `json:"startTime"`
	Incomplete string    `json:"incomplete"` // why kopia stopped early; empty for a full snapshot
	RootEntry  struct {
		entry
		Obj  string `json:"obj"`
		Summ struct {
			Size  int64 `json:"size"`
			Files int64 `json:"files"`
		} `json:"summ"`
	} `json:"rootEntry"`
	Tags map[string]string `json:"tags"`
}

// ParseSnapshots converts `kopia snapshot list --json --all`. A snapshot's
// ID is that of its manifest: snapshots with the same contents share their
// root object.
func ParseSnapshots(raw []byte) ([]backup.Snapshot, error) {
	snaps, _, err := parseSnapshots(raw)
	return snaps, err
}

// parseSnapshots returns the snapshots, and their roots by snapshot ID.
func parseSnapshots(raw []byte) ([]backup.Snapshot, map[string]root, error) {
	var ms []manifest
	if err := json.Unmarshal(raw, &ms); err != nil {
		return nil, nil, fmt.Errorf("parse kopia snapshot list output: %w", err)
	}
	roots := map[string]root{}
	snaps := make([]backup.Snapshot, 0, len(ms))
	for _, m := range ms {
		if m.RootEntry.Obj == "" {
			continue
		}
		roots[m.ID] = root{obj: m.RootEntry.Obj, path: m.Source.Path, entry: m.RootEntry.entry}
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
			ID: m.ID, ShortID: short, Time: m.StartTime,
			Paths: []string{m.Source.Path}, Hostname: m.Source.Host, Tags: tags,
			Unfinished: m.Incomplete != "",
			Summary:    &backup.SnapshotSummary{TotalFilesProcessed: m.RootEntry.Summ.Files, TotalBytesProcessed: m.RootEntry.Summ.Size},
		})
	}
	return snaps, roots, nil
}

func (r *Runner) Snapshots(ctx context.Context, repo backup.Repo) ([]backup.Snapshot, error) {
	out, err := r.run(ctx, repo, "snapshot", "list", "--json", "--all")
	if err != nil {
		return nil, err
	}
	snaps, roots, err := parseSnapshots(out)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.roots == nil {
		r.roots = map[string]root{}
	}
	maps.Copy(r.roots, roots)
	r.mu.Unlock()
	return snaps, nil
}

// Stats sums the newest finished snapshot of every backed-up path.
func (r *Runner) Stats(ctx context.Context, repo backup.Repo) (*backup.RepoStats, error) {
	snaps, err := r.Snapshots(ctx, repo)
	if err != nil {
		return nil, err
	}
	snaps, _ = backup.Finished(snaps)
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

var (
	verifiedObjects  = regexp.MustCompile(`Finished processing (\d+) objects`)
	verifiedContents = regexp.MustCompile(`"verifiedContents":(\d+)`)
)

// Check verifies that the directories of every snapshot can be read and
// that the storage holds the packs behind every file, at the size the index
// expects. kopia answers from the Runner's cache for an index or a directory
// it has read before, so only a new Runner checks the repository itself.
// kopia opens no pack of file data and goes on trying to list a folder it
// may not read, so Check first opens the files of a local repository, all
// but the logs.
func (r *Runner) Check(ctx context.Context, repo backup.Repo) (backup.CheckResult, error) {
	res := backup.CheckResult{Verified: -1, Units: "objects"}
	if local := repo.LocalDir(); local != "" {
		opened, err := backup.OpenFiles(ctx, local, func(rel string) bool {
			return strings.HasSuffix(rel, ".f") && !strings.HasPrefix(rel, "_")
		})
		if err != nil {
			res.Output = err.Error()
			return res, fmt.Errorf("open the files of the repository: %w", err)
		}
		res.Output = fmt.Sprintf("opened %d files of the repository without reading them\n", opened)
	}
	if err := r.connect(ctx, repo); err != nil {
		res.Output = err.Error()
		return res, err
	}
	verify := func(kind string) (string, error) {
		cmd := r.command(ctx, repo, kind, "verify")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		res.Output += out.String()
		if err != nil {
			err = fmt.Errorf("kopia %s verify: %w", kind, err)
		}
		return out.String(), err
	}

	out, err := verify("snapshot")
	if err != nil {
		return res, err
	}
	res.Verified = backup.LastCount(verifiedObjects, out)
	if out, err = verify("content"); err != nil {
		return res, err
	}
	// Creating a repository writes a first content, so none means that the
	// index is gone.
	if backup.LastCount(verifiedContents, out) == 0 {
		return res, errors.New("kopia content verify: the index lists no content, so its files (named x...) are lost")
	}
	return res, nil
}

// root finds what a snapshot recorded of the path it backed up.
func (r *Runner) root(ctx context.Context, repo backup.Repo, snapshotID string) (root, error) {
	r.mu.Lock()
	found, ok := r.roots[snapshotID]
	r.mu.Unlock()
	if ok {
		return found, nil
	}
	if _, err := r.Snapshots(ctx, repo); err != nil {
		return root{}, err
	}
	r.mu.Lock()
	found, ok = r.roots[snapshotID]
	r.mu.Unlock()
	if !ok {
		return root{}, fmt.Errorf("kopia: no snapshot %s", snapshotID)
	}
	return found, nil
}

// object names a path inside a snapshot by its root object, as root/rel.
// Every kopia command that reads files takes this form; `kopia show` takes
// no snapshot ID.
func (r *Runner) object(ctx context.Context, repo backup.Repo, snapshotID, p string) (string, error) {
	top, err := r.root(ctx, repo, snapshotID)
	if err != nil {
		return "", err
	}
	if p == top.path {
		return top.obj, nil
	}
	rel, ok := strings.CutPrefix(p, strings.TrimSuffix(top.path, "/")+"/")
	if !ok {
		return "", fmt.Errorf("kopia: %s is outside snapshot %s of %s", p, snapshotID, top.path)
	}
	return top.obj + "/" + rel, nil
}

// stat reads the entry of obj, as object names it: the snapshot's own for
// its root, else the one in the parent directory.
func (r *Runner) stat(ctx context.Context, repo backup.Repo, snapshotID, obj string) (entry, error) {
	top, err := r.root(ctx, repo, snapshotID)
	if err != nil {
		return entry{}, err
	}
	if obj == top.obj {
		return top.entry, nil
	}
	parent, name := path.Split(path.Clean(obj))
	out, err := r.run(ctx, repo, "show", strings.TrimSuffix(parent, "/"))
	if err != nil {
		// The parent is missing; lost data reads "BLOB not found".
		if te := (*backup.ToolError)(nil); errors.As(err, &te) && strings.HasSuffix(te.Output, ": entry not found") {
			return entry{}, fmt.Errorf("%w: %w", backup.ErrNotInSnapshot, err)
		}
		return entry{}, err
	}
	var dir struct {
		Entries []entry `json:"entries"`
	}
	if err := json.Unmarshal(out, &dir); err != nil {
		return entry{}, fmt.Errorf("parse kopia directory %s: %w", parent, err)
	}
	for _, e := range dir.Entries {
		if e.Name == name {
			return e, nil
		}
	}
	return entry{}, fmt.Errorf("kopia: %s: %w", obj, backup.ErrNotInSnapshot)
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
	top, err := r.root(ctx, repo, snapshotID)
	if err != nil {
		return nil, err
	}
	out, err := r.run(ctx, repo, "ls", "-l", "-r", top.obj)
	if err != nil {
		return nil, err
	}
	var files []backup.LsEntry
	for _, e := range ParseLs(bytes.NewReader(out), top.path, limit) {
		if e.Type == "file" {
			files = append(files, e)
		}
	}
	return files, nil
}

// restoreTo restores one path of a snapshot to dest, where every file
// belongs to the user Refloat runs as.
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

// DumpStream streams a directory as a tar named like the path without its
// leading slash, and a file as its bytes.
func (r *Runner) DumpStream(ctx context.Context, repo backup.Repo, snapshotID, p string) (io.ReadCloser, func() error, error) {
	obj, err := r.object(ctx, repo, snapshotID, p)
	if err != nil {
		return nil, nil, err
	}
	e, err := r.stat(ctx, repo, snapshotID, obj)
	if err != nil {
		return nil, nil, err
	}
	switch e.Type {
	case "d":
		return r.dumpDir(ctx, repo, obj, e, strings.TrimPrefix(p, "/"))
	case "f":
		return r.dumpFile(ctx, repo, snapshotID, p)
	}
	return nil, nil, fmt.Errorf("kopia: %s is neither a file nor a directory", p)
}

// dumpFile restores the file into a scratch directory under ConfigDir and
// streams it from there. The scratch copy is removed when the stream is
// closed.
func (r *Runner) dumpFile(ctx context.Context, repo backup.Repo, snapshotID, p string) (io.ReadCloser, func() error, error) {
	scratch, err := os.MkdirTemp(r.ConfigDir, "dump-")
	if err != nil {
		return nil, nil, err
	}
	dest := filepath.Join(scratch, "x")
	if err := r.restoreTo(ctx, repo, snapshotID, p, dest); err != nil {
		os.RemoveAll(scratch)
		return nil, nil, err
	}
	f, err := os.Open(dest)
	if err != nil {
		os.RemoveAll(scratch)
		return nil, nil, err
	}
	return &cleanup{ReadCloser: f, dir: scratch}, func() error { return nil }, nil
}

// dumpDir streams the tar kopia makes of a directory, whose headers carry
// the owners the snapshot recorded whoever Refloat runs as. The stream
// ends only once kopia has reported success.
func (r *Runner) dumpDir(ctx context.Context, repo backup.Repo, obj string, dir entry, prefix string) (io.ReadCloser, func() error, error) {
	// kopia opens /dev/stdout for reading too, so it never sees the pipe
	// break: closing the stream has to kill it.
	ctx, cancel := context.WithCancel(ctx)
	cmd := r.command(ctx, repo, "restore", obj, "/dev/stdout", "--mode=tar", "--no-progress")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, nil, err
	}
	finish := func() error {
		_, _ = io.Copy(io.Discard, stdout)
		if err := cmd.Wait(); err != nil {
			return backup.Failure(repo, "kopia restore", err, stderr.String())
		}
		return nil
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		defer cancel()
		err := rewriteTar(pw, stdout, dir, prefix, finish)
		if err != nil {
			cancel()
			_ = finish()
		}
		pw.CloseWithError(err)
		done <- err
	}()
	return &dirStream{PipeReader: pr, cancel: cancel}, func() error { return <-done }, nil
}

type dirStream struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (s *dirStream) Close() error {
	s.cancel()
	return s.PipeReader.Close()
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

// rewriteTar copies a tar made by kopia, which names entries relative to
// the restored directory and leaves that directory out: it adds the
// directory's own entry and puts prefix before every name. finish reports
// kopia's outcome, and w gets the end of the archive only when it is nil.
func rewriteTar(w io.Writer, src io.Reader, dir entry, prefix string, finish func() error) error {
	mode, err := strconv.ParseUint("0"+dir.Mode, 8, 32)
	if err != nil {
		return fmt.Errorf("kopia mode of %s: %w", prefix, err)
	}
	tw := tar.NewWriter(w)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeDir, Name: path.Join(prefix, ".") + "/", Mode: unixMode(fs.FileMode(mode)),
		Uid: dir.UID, Gid: dir.GID, ModTime: dir.MTime, Format: tar.FormatPAX,
	}); err != nil {
		return err
	}
	tr := tar.NewReader(src)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			if err := finish(); err != nil {
				return err
			}
			return tw.Close()
		}
		if err != nil {
			return cutShort(err, finish)
		}
		hdr.Name = path.Join(prefix, hdr.Name)
		if hdr.Typeflag == tar.TypeDir {
			hdr.Name += "/"
		}
		hdr.Mode = unixMode(fs.FileMode(hdr.Mode))
		hdr.Format = tar.FormatPAX
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); errors.Is(err, io.ErrUnexpectedEOF) {
			return cutShort(err, finish)
		} else if err != nil {
			return err
		}
	}
}

// cutShort explains an unreadable archive by kopia's own error, if any.
func cutShort(err error, finish func() error) error {
	if failed := finish(); failed != nil {
		return failed
	}
	return fmt.Errorf("read kopia restore stream: %w", err)
}

// unixMode converts the mode bits kopia stores and writes in its tar
// headers, those of an fs.FileMode, to the ones a tar header holds.
func unixMode(m fs.FileMode) int64 {
	mode := int64(m.Perm())
	if m&fs.ModeSetuid != 0 {
		mode |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		mode |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		mode |= 0o1000
	}
	return mode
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
