// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package restic wraps the pinned restic binary. It exposes read
// operations only: snapshots, stats, and (for drills) check, restore,
// dump. Nothing in this package can create, modify, or prune a user's
// repository; write subcommands simply have no entry point here, and
// every invocation passes --no-lock so even lock files are never
// written to a repository (design doc, "The two-plane security
// model"; append-only credentials recommended).
package restic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aimd54/refloat/internal/backup"
)

// PinnedVersion is the restic release Refloat's output contracts are
// tested against (tools/get-restic.sh downloads exactly this).
const PinnedVersion = "0.19.1"

// The shared types, so a *Runner is a backup.Tool.
type (
	Repo            = backup.Repo
	Snapshot        = backup.Snapshot
	SnapshotSummary = backup.SnapshotSummary
	RepoStats       = backup.RepoStats
	LsEntry         = backup.LsEntry
	RestoreSummary  = backup.RestoreSummary
)

var _ backup.Tool = (*Runner)(nil)
var _ backup.DirStater = (*Runner)(nil)

type Runner struct {
	Bin      string // absolute path to the restic binary
	CacheDir string // restic metadata cache; lives under the data dir
}

// ResolveBinary locates restic: explicit setting > REFLOAT_RESTIC_BIN >
// a .tools/restic found walking up from the working directory > PATH.
func ResolveBinary(configured string) (string, error) {
	return backup.ResolveBinary("restic", "REFLOAT_RESTIC_BIN", configured)
}

func (r *Runner) command(ctx context.Context, repo Repo, args ...string) *exec.Cmd {
	return r.commandRaw(ctx, repo, append([]string{"--json"}, args...)...)
}

// commandRaw builds an invocation without --json, for subcommands that
// emit raw bytes (dump) or unreliable JSON (check). --no-lock always.
func (r *Runner) commandRaw(ctx context.Context, repo Repo, args ...string) *exec.Cmd {
	full := append([]string{"--no-lock"}, args...)
	cmd := exec.CommandContext(ctx, r.Bin, full...)
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"RESTIC_REPOSITORY=" + repo.URI,
		"RESTIC_PASSWORD=" + repo.Password,
	}
	if r.CacheDir != "" {
		env = append(env, "RESTIC_CACHE_DIR="+r.CacheDir)
	}
	for k, v := range repo.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	return cmd
}

// maxAttempts is how often restic may fail to reach a repository's
// config file when listing snapshots, which takes about 20 seconds.
// restic itself goes on for 15 minutes.
const maxAttempts = 5

// attempts collects restic's stderr and gives up on a repository that
// stays out of reach.
type attempts struct {
	buf    bytes.Buffer
	limit  int
	giveUp func()
}

func (a *attempts) Write(p []byte) (int, error) {
	n, err := a.buf.Write(p)
	if a.limit > 0 && bytes.Count(a.buf.Bytes(), []byte("(<config/>)"+backup.Retrying)) >= a.limit {
		a.giveUp()
	}
	return n, err
}

func (r *Runner) run(ctx context.Context, repo Repo, args ...string) ([]byte, error) {
	return r.runAttempts(ctx, repo, 0, args...)
}

// runAttempts is run, given up after limit failed attempts to reach the
// repository; 0 leaves that to restic.
func (r *Runner) runAttempts(ctx context.Context, repo Repo, limit int, args ...string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := r.command(ctx, repo, args...)
	var stdout bytes.Buffer
	stderr := attempts{limit: limit, giveUp: cancel}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, backup.Failure(repo, "restic "+args[0], err, stderr.buf.String())
	}
	return stdout.Bytes(), nil
}

// runPlain executes without --json for subcommands whose JSON support
// is unreliable (check); it still passes --no-lock.
func (r *Runner) runPlain(ctx context.Context, repo Repo, args ...string) (string, error) {
	cmd := r.commandRaw(ctx, repo, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err != nil {
		return out.String(), fmt.Errorf("restic %s: %w", args[0], err)
	}
	return out.String(), nil
}

var (
	// checkedSnapshots finds "3 / 3 snapshots", or "0 snapshots" for a
	// repository without any.
	checkedSnapshots = regexp.MustCompile(`(?m)(\d+)(?: / \d+)? snapshots$`)
	packName         = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Check runs the structural repository check (drill L1), which restic does
// with an empty cache. restic compares the size of each data pack with the
// index and opens none of them, so Check opens those of a local repository.
func (r *Runner) Check(ctx context.Context, repo Repo) (backup.CheckResult, error) {
	out, err := r.runPlain(ctx, repo, "check")
	res := backup.CheckResult{Output: out, Verified: backup.LastCount(checkedSnapshots, out), Units: "snapshots"}
	dir := repo.LocalDir()
	if err != nil || dir == "" {
		return res, err
	}
	opened, err := backup.OpenFiles(ctx, filepath.Join(dir, "data"), func(rel string) bool {
		return packName.MatchString(filepath.Base(rel))
	})
	if err != nil {
		res.Output = err.Error() + "\n" + res.Output
		return res, fmt.Errorf("open the packs: %w", err)
	}
	res.Output += fmt.Sprintf("opened %d packs without reading them\n", opened)
	return res, nil
}

// Ls lists snapshot contents (streamed JSON lines), capped at limit
// file entries to keep huge snapshots cheap to sample.
func (r *Runner) Ls(ctx context.Context, repo Repo, snapshotID string, limit int) ([]LsEntry, error) {
	cmd := r.command(ctx, repo, "ls", snapshotID)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var entries []LsEntry
	dec := json.NewDecoder(stdout)
	for dec.More() && len(entries) < limit {
		var e LsEntry
		if err := dec.Decode(&e); err != nil {
			break
		}
		if e.Type == "file" && e.Path != "" {
			entries = append(entries, e)
		}
	}
	// Drain so restic can exit cleanly even when we stop early.
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil && len(entries) == 0 {
		return nil, backup.Failure(repo, "restic ls", err, stderr.String())
	}
	return entries, nil
}

// DumpHead reads the first n bytes of a file inside a snapshot:
// enough to sniff pg_dump formats (PGDMP magic, gzip magic).
func (r *Runner) DumpHead(ctx context.Context, repo Repo, snapshotID, path string, n int) ([]byte, error) {
	headCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := r.commandRaw(headCtx, repo, "dump", snapshotID, path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	head := make([]byte, n)
	read, _ := io.ReadFull(stdout, head)
	cancel() // stop restic; we only needed the head
	_ = cmd.Wait()
	if read == 0 {
		return nil, fmt.Errorf("restic dump %s: no data", path)
	}
	return head[:read], nil
}

// DirMeta reads the owner and mode of a directory in a snapshot, which
// "restic dump" does not include in its archive.
func (r *Runner) DirMeta(ctx context.Context, repo Repo, snapshotID, path string) (*backup.DirMeta, error) {
	cmd := r.command(ctx, repo, "ls", snapshotID, path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, backup.Failure(repo, "restic ls "+path, err, stderr.String())
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var node struct {
			Type string      `json:"type"`
			Path string      `json:"path"`
			UID  int         `json:"uid"`
			GID  int         `json:"gid"`
			Mode os.FileMode `json:"mode"`
		}
		if err := dec.Decode(&node); err != nil {
			return nil, fmt.Errorf("restic ls %s: %w", path, err)
		}
		if node.Type != "dir" || node.Path != path {
			continue
		}
		mode := uint32(node.Mode.Perm())
		for bit, unix := range map[os.FileMode]uint32{os.ModeSetuid: 0o4000, os.ModeSetgid: 0o2000, os.ModeSticky: 0o1000} {
			if node.Mode&bit != 0 {
				mode |= unix
			}
		}
		return &backup.DirMeta{UID: node.UID, GID: node.GID, Mode: mode}, nil
	}
	return nil, fmt.Errorf("restic ls: %s is not a directory in snapshot %s", path, snapshotID)
}

// missingPath matches what "restic dump" says of a path, or of its parent,
// that the snapshot does not hold.
var missingPath = regexp.MustCompile(`(?m)^Fatal: cannot dump file: path ".*" not found in snapshot$`)

// DumpStream streams a file out of a snapshot. The returned closer must
// be called; wait reports the restic exit status once the stream is
// consumed.
func (r *Runner) DumpStream(ctx context.Context, repo Repo, snapshotID, path string) (io.ReadCloser, func() error, error) {
	cmd := r.commandRaw(ctx, repo, "dump", snapshotID, path)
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
			failure := backup.Failure(repo, "restic dump", err, stderr.String())
			if missingPath.MatchString(stderr.String()) {
				return fmt.Errorf("%w: %w", backup.ErrNotInSnapshot, failure)
			}
			return failure
		}
		return nil
	}
	return stdout, wait, nil
}

// Restore restores the given paths from a snapshot into target and
// verifies the restored data against the repository (drill L2). It
// writes only to target: a scratch directory owned by the drill.
func (r *Runner) Restore(ctx context.Context, repo Repo, snapshotID string, includes []string, target string) (*RestoreSummary, error) {
	args := []string{"restore", snapshotID, "--target", target, "--verify"}
	for _, inc := range includes {
		args = append(args, "--include", inc)
	}
	out, err := r.run(ctx, repo, args...)
	if err != nil {
		return nil, err
	}
	// Output is a stream of JSON lines; the summary is last.
	var summary *RestoreSummary
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var line RestoreSummary
		if err := dec.Decode(&line); err != nil {
			break
		}
		if line.MessageType == "summary" {
			s := line
			summary = &s
		}
	}
	if summary == nil {
		return nil, fmt.Errorf("restic restore: no summary in output")
	}
	// restic counts the directories it recreates as restored files; count
	// regular files on disk instead, as the other tools do.
	return backup.Count(target, len(includes))
}

// Version returns the version string of the resolved binary.
func (r *Runner) Version(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, r.Bin, "version")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (r *Runner) Snapshots(ctx context.Context, repo Repo) ([]Snapshot, error) {
	out, err := r.runAttempts(ctx, repo, maxAttempts, "snapshots")
	if err != nil {
		return nil, err
	}
	return ParseSnapshots(out)
}

func ParseSnapshots(raw []byte) ([]Snapshot, error) {
	var snaps []Snapshot
	if err := json.Unmarshal(raw, &snaps); err != nil {
		return nil, fmt.Errorf("parse restic snapshots output: %w", err)
	}
	return snaps, nil
}

func (r *Runner) Stats(ctx context.Context, repo Repo) (*RepoStats, error) {
	out, err := r.run(ctx, repo, "stats", "--mode", "raw-data")
	if err != nil {
		return nil, err
	}
	var stats RepoStats
	if err := json.Unmarshal(out, &stats); err != nil {
		return nil, fmt.Errorf("parse restic stats output: %w", err)
	}
	return &stats, nil
}
