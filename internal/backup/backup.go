// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package backup is what Refloat needs from a backup tool, whichever it
// is: a repository's snapshots and size for the collector, and check,
// list, dump and restore for the drills. Every operation is a read; no
// Tool can create, change or prune a backup. restic, borg and kopia each
// implement Tool in their own package, and internal/backup/tools opens
// the right one for a repository's kind.
package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The repository kinds Refloat understands, as stored on a repository.
const (
	KindRestic = "restic"
	KindBorg   = "borg"
	KindKopia  = "kopia"
)

// Kinds lists them in the order the interface offers them.
var Kinds = []string{KindRestic, KindBorg, KindKopia}

// Known reports whether kind is one of Kinds.
func Known(kind string) bool {
	for _, k := range Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// Repo is everything needed to open a repository read-only.
type Repo struct {
	URI      string
	Password string
	Env      map[string]string // extra env (e.g. S3 credentials), values decrypted by the caller
}

// Snapshot is one point-in-time copy of some paths. Paths are absolute,
// as they were on the backed-up host. ID is what the tool's other
// operations take; ShortID is for people.
type Snapshot struct {
	ID       string           `json:"id"`
	ShortID  string           `json:"short_id"`
	Time     time.Time        `json:"time"`
	Paths    []string         `json:"paths"`
	Hostname string           `json:"hostname"`
	Tags     []string         `json:"tags"`
	Summary  *SnapshotSummary `json:"summary,omitempty"`
	// Unfinished marks what the tool saved of a backup before it ended. It
	// lacks files, so it never counts as a backup.
	Unfinished bool `json:"unfinished,omitempty"`
}

// Finished returns the snapshots of backups that ran to their end, and how
// many unfinished ones have no newer finished snapshot of the same paths.
func Finished(snaps []Snapshot) (finished []Snapshot, unfinished int) {
	source := func(s Snapshot) string { return s.Hostname + "\x00" + strings.Join(s.Paths, "\x00") }
	newest := map[string]time.Time{}
	for _, s := range snaps {
		if s.Unfinished {
			continue
		}
		finished = append(finished, s)
		if s.Time.After(newest[source(s)]) {
			newest[source(s)] = s.Time
		}
	}
	for _, s := range snaps {
		if s.Unfinished && s.Time.After(newest[source(s)]) {
			unfinished++
		}
	}
	return finished, unfinished
}

type SnapshotSummary struct {
	TotalFilesProcessed int64 `json:"total_files_processed"`
	TotalBytesProcessed int64 `json:"total_bytes_processed"`
}

// RepoStats is a repository's size.
type RepoStats struct {
	TotalSize      int64 `json:"total_size"`
	TotalFileCount int64 `json:"total_file_count"`
	SnapshotsCount int   `json:"snapshots_count"`
}

// LsEntry is one node inside a snapshot. Path is absolute; Type is
// "file", "dir" or "symlink".
type LsEntry struct {
	Name  string    `json:"name"`
	Type  string    `json:"type"`
	Path  string    `json:"path"`
	Size  int64     `json:"size"`
	MTime time.Time `json:"mtime"`
}

// RestoreSummary counts what a restore wrote.
type RestoreSummary struct {
	MessageType   string `json:"message_type"`
	TotalFiles    int64  `json:"total_files"`
	FilesRestored int64  `json:"files_restored"`
	TotalBytes    int64  `json:"total_bytes"`
	BytesRestored int64  `json:"bytes_restored"`
}

// CheckResult is what a Tool's check says it did.
type CheckResult struct {
	// Output comes as the tool printed it, whatever the outcome: it can
	// hold credentials, so pass it through Repo.Scrub before keeping it.
	Output string
	// Verified counts what the check went through, in Units ("snapshots",
	// "archives" or "objects"). It is -1 when the output does not say.
	Verified int
	Units    string
	// DataRead tells whether the check read the stored file contents.
	DataRead bool
}

// Lister is the collector's part of a Tool.
type Lister interface {
	Snapshots(ctx context.Context, repo Repo) ([]Snapshot, error)
	Stats(ctx context.Context, repo Repo) (*RepoStats, error)
}

// Tool is a backup tool, driven read-only.
type Tool interface {
	Lister
	// Check verifies the repository's structure (drill L1). A tool may
	// answer from a cache that an earlier call on the same Tool filled.
	Check(ctx context.Context, repo Repo) (CheckResult, error)
	// Ls lists up to limit files of a snapshot.
	Ls(ctx context.Context, repo Repo, snapshotID string, limit int) ([]LsEntry, error)
	// DumpHead reads the first n bytes of DumpStream.
	DumpHead(ctx context.Context, repo Repo, snapshotID, path string, n int) ([]byte, error)
	// DumpStream streams a path out of a snapshot: a file's bytes, or a
	// directory as a tar whose entries are named by their path without
	// the leading slash. wait reports the outcome once the stream is
	// consumed; the stream must be closed. For a path that the snapshot
	// lacks, one of the two errors is an ErrNotInSnapshot.
	DumpStream(ctx context.Context, repo Repo, snapshotID, path string) (io.ReadCloser, func() error, error)
	// Restore writes the given paths (absolute, as listed by Ls) under
	// target, each at target+path, and checks what it wrote against the
	// repository where the tool can.
	Restore(ctx context.Context, repo Repo, snapshotID string, includes []string, target string) (*RestoreSummary, error)
}

// ErrNotInSnapshot is the error of a path that the snapshot does not hold.
var ErrNotInSnapshot = errors.New("not in the snapshot")

// DirMeta is a directory's owner and permission bits.
type DirMeta struct {
	UID, GID int
	Mode     uint32
}

// DirStater is implemented by a Tool whose DumpStream leaves out the
// entry of the dumped directory itself.
type DirStater interface {
	DirMeta(ctx context.Context, repo Repo, snapshotID, path string) (*DirMeta, error)
}

// ResolveBinary locates a tool's binary: the configured path, then the
// environment variable env, then a trusted .tools/<name> found walking up
// from the working directory (trustedTool), then PATH.
func ResolveBinary(name, env, configured string) (string, error) {
	if configured != "" {
		return configured, nil
	}
	if v := os.Getenv(env); v != "" {
		return v, nil
	}
	if dir, err := os.Getwd(); err == nil {
		for range 6 {
			candidate := filepath.Join(dir, ".tools", name)
			if info, err := os.Stat(candidate); err == nil && info.Mode()&0o111 != 0 && trustedTool(candidate) {
				return candidate, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	if path, err := exec.LookPath(name); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("%s binary not found: install %s, set %s, or set its path in settings", name, name, env)
}

// trustedTool reports whether a .tools binary may run: it and its
// directory belong to root or the current user and are not world-writable.
func trustedTool(path string) bool {
	for _, p := range []string{path, filepath.Dir(path)} {
		info, err := os.Stat(p)
		if err != nil {
			return false
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || (st.Uid != 0 && int(st.Uid) != os.Getuid()) || info.Mode().Perm()&0o002 != 0 {
			return false
		}
	}
	return true
}

// Tail keeps the end of a tool's error output short enough for an error
// message.
func Tail(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// Head reads the first n bytes of a tool's DumpStream and stops it.
func Head(ctx context.Context, t Tool, repo Repo, snapshotID, path string, n int) ([]byte, error) {
	headCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, wait, err := t.DumpStream(headCtx, repo, snapshotID, path)
	if err != nil {
		return nil, err
	}
	head := make([]byte, n)
	read, _ := io.ReadFull(stream, head)
	cancel()
	stream.Close()
	_ = wait()
	if read == 0 {
		return nil, fmt.Errorf("dump %s: no data", path)
	}
	return head[:read], nil
}

// LastCount returns the number captured by the last match of re in a
// tool's output, or -1 when there is none.
func LastCount(re *regexp.Regexp, out string) int {
	all := re.FindAllStringSubmatch(out, -1)
	if len(all) == 0 {
		return -1
	}
	n, err := strconv.Atoi(all[len(all)-1][1])
	if err != nil {
		return -1
	}
	return n
}

// LocalDir returns the directory of a repository on this machine, or ""
// for a remote one.
func (r Repo) LocalDir() string {
	for _, prefix := range []string{"local:", "filesystem:"} {
		if dir, ok := strings.CutPrefix(r.URI, prefix); ok {
			return dir
		}
	}
	if filepath.IsAbs(r.URI) {
		return r.URI
	}
	return ""
}

// OpenFiles opens every regular file under dir whose path, relative to dir,
// is accepted by want, without reading it. It returns how many opened, and
// the error of the first that did not. A file removed meanwhile is skipped.
func OpenFiles(ctx context.Context, dir string, want func(rel string) bool) (int, error) {
	opened := 0
	// The trailing separator follows dir when it is a symbolic link.
	err := filepath.WalkDir(dir+string(filepath.Separator), func(p string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if rel, err := filepath.Rel(dir, p); err != nil || !d.Type().IsRegular() || !want(rel) {
			return err
		}
		f, err := os.Open(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		opened++
		return f.Close()
	})
	return opened, err
}

// Count totals the regular files restored under target, for tools that
// report no summary of their own.
func Count(target string, wanted int) (*RestoreSummary, error) {
	s := &RestoreSummary{MessageType: "summary", TotalFiles: int64(wanted)}
	err := filepath.WalkDir(target, func(_ string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		s.FilesRestored++
		s.BytesRestored += info.Size()
		return nil
	})
	s.TotalBytes = s.BytesRestored
	return s, err
}
