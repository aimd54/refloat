// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package borg drives the borg binary (1.2 and later) read-only. Every
// invocation passes --bypass-lock, so not even a lock file is written to
// a repository; create, delete, prune and compact have no entry point
// here. Borg's per-user state (cache, keys of known repositories) lives
// under BaseDir, inside Refloat's data directory.
package borg

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/backup"
)

// Runner runs one borg binary.
type Runner struct {
	Bin     string // absolute path to borg
	BaseDir string // BORG_BASE_DIR: borg's cache, config and security state
}

var _ backup.Tool = (*Runner)(nil)

// ResolveBinary locates borg: setting > REFLOAT_BORG_BIN > .tools/borg > PATH.
func ResolveBinary(configured string) (string, error) {
	return backup.ResolveBinary("borg", "REFLOAT_BORG_BIN", configured)
}

// History is how many recent archives Snapshots lists. Of the older ones it
// lists the newest of each set of backed-up paths that the recent ones lack,
// up to maxOlder.
const (
	History  = 50
	maxOlder = 50
)

func (r *Runner) command(ctx context.Context, repo backup.Repo, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, r.Bin, append([]string{"--bypass-lock"}, args...)...)
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"BORG_PASSPHRASE=" + repo.Password,
		// Never prompt: a drill has no one to answer.
		"BORG_RELOCATED_REPO_ACCESS_IS_OK=yes",
		"BORG_UNKNOWN_UNENCRYPTED_REPO_ACCESS_IS_OK=yes",
		"BORG_DISPLAY_PASSPHRASE=no",
	}
	if r.BaseDir != "" {
		env = append(env, "BORG_BASE_DIR="+r.BaseDir)
	}
	for k, v := range repo.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	return cmd
}

func (r *Runner) run(ctx context.Context, repo backup.Repo, args ...string) ([]byte, error) {
	cmd := r.command(ctx, repo, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, backup.Failure(repo, "borg "+args[0], err, stderr.String())
	}
	return stdout.Bytes(), nil
}

func archive(repo backup.Repo, name string) string { return repo.URI + "::" + name }

// rel turns an absolute path into the form borg stores (no leading slash).
func rel(p string) string { return strings.TrimPrefix(p, "/") }

// Borg prints naive timestamps in the local time of the process that
// runs it, which is this one.
func parseTime(s string) time.Time {
	for _, layout := range []string{"2006-01-02T15:04:05.000000", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	return time.Time{}
}

type infoArchive struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Start       string   `json:"start"`
	Hostname    string   `json:"hostname"`
	CommandLine []string `json:"command_line"`
	Stats       struct {
		OriginalSize int64 `json:"original_size"`
		NFiles       int64 `json:"nfiles"`
	} `json:"stats"`
}

// checkpointRe matches the names borg reserves for the checkpoints it saves
// while an archive is being created.
var checkpointRe = regexp.MustCompile(`\.checkpoint(\.\d+)?$`)

// ParseInfo converts `borg info --json` over archives into snapshots.
func ParseInfo(raw []byte) ([]backup.Snapshot, error) {
	var out struct {
		Archives []infoArchive `json:"archives"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse borg info output: %w", err)
	}
	snaps := make([]backup.Snapshot, 0, len(out.Archives))
	for _, a := range out.Archives {
		short := a.ID
		if len(short) > 8 {
			short = short[:8]
		}
		snaps = append(snaps, backup.Snapshot{
			ID: a.Name, ShortID: short, Time: parseTime(a.Start),
			Paths: archivePaths(a.CommandLine), Hostname: a.Hostname,
			Unfinished: checkpointRe.MatchString(a.Name),
			Summary:    &backup.SnapshotSummary{TotalFilesProcessed: a.Stats.NFiles, TotalBytesProcessed: a.Stats.OriginalSize},
		})
	}
	return snaps, nil
}

// archivePaths reads the backed-up paths off an archive's recorded
// command line: borg keeps no other list of them. They are the
// positional arguments after REPO::ARCHIVE.
func archivePaths(cmdline []string) []string {
	var paths []string
	after := false
	for _, arg := range cmdline {
		if !after {
			after = strings.Contains(arg, "::")
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		paths = append(paths, filepath.Clean(arg))
	}
	return paths
}

func (r *Runner) Snapshots(ctx context.Context, repo backup.Repo) ([]backup.Snapshot, error) {
	out, err := r.run(ctx, repo, "info", "--json", "--last", fmt.Sprint(History), repo.URI)
	if err != nil {
		return nil, err
	}
	snaps, err := ParseInfo(out)
	if err != nil || len(snaps) < History {
		return snaps, err
	}
	// "borg info" reads the listing of every archive it is asked about.
	// "borg list" reads one small object per archive.
	out, err = r.run(ctx, repo, "list", "--json", "--format", "{command_line}", repo.URI)
	if err != nil {
		return nil, err
	}
	older, err := olderPaths(out, snaps)
	if err != nil {
		return nil, err
	}
	for _, name := range older {
		out, err := r.run(ctx, repo, "info", "--json", archive(repo, name))
		if err != nil {
			return nil, err
		}
		more, err := ParseInfo(out)
		if err != nil {
			return nil, err
		}
		snaps = append(snaps, more...)
	}
	return snaps, nil
}

// olderPaths reads `borg list --json` with the command lines, oldest archive
// first, and names the newest finished archive of each set of paths that
// recent has no finished one of, up to maxOlder.
func olderPaths(raw []byte, recent []backup.Snapshot) ([]string, error) {
	var out struct {
		Archives []infoArchive `json:"archives"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse borg list output: %w", err)
	}
	key := func(paths []string) string { return strings.Join(slices.Sorted(slices.Values(paths)), "\x00") }
	seen := map[string]bool{key(nil): true}
	for _, s := range recent {
		if !s.Unfinished {
			seen[key(s.Paths)] = true
		}
	}
	var names []string
	for _, a := range slices.Backward(out.Archives) {
		if checkpointRe.MatchString(a.Name) {
			continue
		}
		if k := key(archivePaths(a.CommandLine)); !seen[k] && len(names) < maxOlder {
			seen[k] = true
			names = append(names, a.Name)
		}
	}
	return names, nil
}

func (r *Runner) Stats(ctx context.Context, repo backup.Repo) (*backup.RepoStats, error) {
	out, err := r.run(ctx, repo, "info", "--json", repo.URI)
	if err != nil {
		return nil, err
	}
	var info struct {
		Cache struct {
			Stats struct {
				UniqueCSize int64 `json:"unique_csize"`
			} `json:"stats"`
		} `json:"cache"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, fmt.Errorf("parse borg info output: %w", err)
	}
	return &backup.RepoStats{TotalSize: info.Cache.Stats.UniqueCSize}, nil
}

// analyzed matches the line borg prints for each archive it checks.
var analyzed = regexp.MustCompile(`(?m)^Analyzing archive .* \(\d+/\d+\)\r?\n`)

// Check reads every segment of the repository against its checksums, then
// the metadata of every archive. The lines that name the archives are
// counted and left out of the output.
func (r *Runner) Check(ctx context.Context, repo backup.Repo) (backup.CheckResult, error) {
	cmd := r.command(ctx, repo, "check", "--verbose", repo.URI)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	res := backup.CheckResult{
		Output:   analyzed.ReplaceAllString(out.String(), ""),
		Verified: len(analyzed.FindAllString(out.String(), -1)),
		Units:    "archives",
		DataRead: true,
	}
	if err != nil {
		return res, fmt.Errorf("borg check: %w", err)
	}
	return res, nil
}

type lsLine struct {
	Type  string `json:"type"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	MTime string `json:"mtime"`
}

func (l lsLine) entry() backup.LsEntry {
	kind := map[string]string{"-": "file", "d": "dir", "l": "symlink"}[l.Type]
	if kind == "" {
		kind = l.Type
	}
	return backup.LsEntry{Name: filepath.Base(l.Path), Type: kind, Path: "/" + l.Path, Size: l.Size, MTime: parseTime(l.MTime)}
}

// list streams an archive's entries under paths to visit until it
// returns false.
func (r *Runner) list(ctx context.Context, repo backup.Repo, name string, paths []string, visit func(backup.LsEntry) bool) error {
	listCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	args := append([]string{"list", "--json-lines", archive(repo, name)}, paths...)
	cmd := r.command(listCtx, repo, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	stopped := false
	for sc.Scan() {
		var l lsLine
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		if !visit(l.entry()) {
			stopped = true
			cancel()
			break
		}
	}
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil && !stopped {
		return backup.Failure(repo, "borg list", err, stderr.String())
	}
	return nil
}

func (r *Runner) Ls(ctx context.Context, repo backup.Repo, snapshotID string, limit int) ([]backup.LsEntry, error) {
	var entries []backup.LsEntry
	err := r.list(ctx, repo, snapshotID, nil, func(e backup.LsEntry) bool {
		if e.Type == "file" {
			entries = append(entries, e)
		}
		return len(entries) < limit
	})
	if err != nil && len(entries) == 0 {
		return nil, err
	}
	return entries, nil
}

// isDir reports whether path is a directory in the archive.
func (r *Runner) isDir(ctx context.Context, repo backup.Repo, name, path string) (bool, error) {
	found, dir := false, false
	err := r.list(ctx, repo, name, []string{rel(path)}, func(e backup.LsEntry) bool {
		if e.Path == path {
			found, dir = true, e.Type == "dir"
			return false
		}
		return true
	})
	if err != nil {
		return false, err
	}
	if !found {
		return false, fmt.Errorf("borg: %s, archive %s: %w", path, name, backup.ErrNotInSnapshot)
	}
	return dir, nil
}

func (r *Runner) DumpStream(ctx context.Context, repo backup.Repo, snapshotID, path string) (io.ReadCloser, func() error, error) {
	dir, err := r.isDir(ctx, repo, snapshotID, path)
	if err != nil {
		return nil, nil, err
	}
	// A directory leaves as a tar (export-tar names entries without the
	// leading slash, as Tool promises); a file as its bytes.
	args := []string{"extract", "--stdout", archive(repo, snapshotID), rel(path)}
	if dir {
		args = []string{"export-tar", archive(repo, snapshotID), "-", rel(path)}
	}
	cmd := r.command(ctx, repo, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	wait := func() error {
		if err := cmd.Wait(); err != nil {
			return backup.Failure(repo, "borg "+args[0], err, stderr.String())
		}
		return nil
	}
	return stdout, wait, nil
}

func (r *Runner) DumpHead(ctx context.Context, repo backup.Repo, snapshotID, path string, n int) ([]byte, error) {
	return backup.Head(ctx, r, repo, snapshotID, path, n)
}

// Restore extracts the paths into target. Borg checks every chunk it
// reads against its id, so what lands on disk is what was backed up.
func (r *Runner) Restore(ctx context.Context, repo backup.Repo, snapshotID string, includes []string, target string) (*backup.RestoreSummary, error) {
	if err := os.MkdirAll(target, 0o700); err != nil {
		return nil, err
	}
	args := []string{"extract", archive(repo, snapshotID)}
	for _, inc := range includes {
		args = append(args, rel(inc))
	}
	cmd := r.command(ctx, repo, args...)
	cmd.Dir = target
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, backup.Failure(repo, "borg extract", err, stderr.String())
	}
	return backup.Count(target, len(includes))
}
