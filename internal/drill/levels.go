// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/collect/resticcol"
	"github.com/aimd54/refloat/internal/composegen"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

// runContext carries everything a level implementation needs for one run.
type runContext struct {
	drill     store.Drill
	service   store.Service
	budgets   Budgets
	evidence  *Recorder
	metrics   map[string]any
	workspace string // scratch dir, removed after the run

	// tools keeps its caches in the workspace, empty at the start: what a
	// drill checks and restores comes from the repository during the run.
	tools *tools.Opener

	outside []closure.Outside
	chosen  map[mapping.Subject]snapshotChoice
}

// --- L0: config resurrection -------------------------------------------

// runL0 proves the runtime definition can be reconstructed from
// observations alone. If a compose CLI is available the artifact is
// validated with `docker compose config`; otherwise the structural
// generation itself is the (weaker, recorded) proof.
func (e *Engine) runL0(ctx context.Context, rc *runContext) error {
	res, err := composegen.Generate(e.st, rc.service.ID)
	if err != nil {
		return failf(FailInternal, "compose generation: %v", err)
	}
	rc.evidence.Step("generate", "reconstruct compose definition from observed state", strings.Join(res.Notes, "\n"), nil)
	if err := rc.evidence.Artifact("compose.yaml", res.ComposeYAML); err != nil {
		return failf(FailInternal, "store artifact: %v", err)
	}
	if len(res.EnvTemplate) > 0 {
		if err := rc.evidence.Artifact("env.template", res.EnvTemplate); err != nil {
			return failf(FailInternal, "store artifact: %v", err)
		}
	}
	rc.metrics["notes"] = res.Notes

	composePath := filepath.Join(rc.workspace, "compose.yaml")
	if err := os.WriteFile(composePath, res.ComposeYAML, 0o600); err != nil {
		return failf(FailInternal, "write workspace: %v", err)
	}

	if _, err := exec.LookPath("docker"); err == nil {
		cmd := exec.CommandContext(ctx, "docker", "compose", "-f", composePath, "config", "--quiet")
		out, err := cmd.CombinedOutput()
		rc.evidence.Step("validate", "docker compose config --quiet", string(out), err)
		if err != nil {
			return failf(FailInternal, "compose validation failed: %v: %s", err, truncate(string(out), 300))
		}
		rc.metrics["validation"] = "docker compose config"
	} else {
		rc.evidence.Step("validate", "docker CLI unavailable; structural validation only", "", nil)
		rc.metrics["validation"] = "structural"
	}
	return nil
}

// --- L1: repository integrity ------------------------------------------

// runL1 has each mapped repository checked by its tool. The check of a
// repository that lost its records, or that never had any, finds nothing
// wrong, so a pass also takes a listed snapshot of every mapped path and a
// check that went through something.
func (e *Engine) runL1(ctx context.Context, rc *runContext) error {
	repos, err := e.mappedRepos(rc.service.ID)
	if err != nil {
		return failf(FailInternal, "resolve mapped repos: %v", err)
	}
	if len(repos) == 0 {
		return failf(FailSnapshotMissing, "service %s has no confirmed backup mapping", rc.service.Name)
	}
	subjects, err := e.confirmedSubjects(rc.service.ID)
	if err != nil {
		return failf(FailInternal, "resolve mappings: %v", err)
	}
	var notes []string
	for _, row := range repos {
		runner, err := rc.tools.Open(row.Kind)
		if err != nil {
			return failf(FailInternal, "%v", err)
		}
		repo, err := e.openRepo(row, rc.evidence)
		if err != nil {
			return failf(FailRepoUnreachable, "credentials for %s: %v", row.ID, err)
		}
		// Listed before the check, which then covers every snapshot listed.
		// The check explains a repository that cannot be read better than
		// the list does, so a failed list is reported after it.
		snaps, listErr := e.listSnapshots(ctx, rc, row, *repo)

		res, err := runner.Check(ctx, *repo)
		rc.evidence.Step("check", kindName(row)+" check on repo "+row.ID, repo.Scrub(res.Output), err)
		if err != nil {
			return checkFailure(ctx, row, repo, res.Output, err)
		}
		if listErr != nil {
			return listErr
		}
		for _, subj := range subjects {
			if subj.RepoID != row.ID {
				continue
			}
			newest := newestCovering(snaps, subj.Path)
			if newest == nil {
				return failf(FailSnapshotMissing, "repo %s passed its check but holds no snapshot of %s among the %d it lists: "+
					"none was made, or they were removed, or the files that record them are lost", row.ID, subj.Path, len(snaps))
			}
			rc.evidence.Step("snapshots", fmt.Sprintf("newest snapshot of %s: %s, taken %s", subj.Path, newest.ID, newest.Time.UTC().Format(time.RFC3339)), "", nil)
		}
		if res.Verified == 0 {
			return failf(FailIntegrity, "%s check on repo %s went through 0 %s, though the repository lists %d snapshots",
				kindName(row), row.ID, res.Units, len(snaps))
		}
		notes = append(notes, checkNote(kindName(row), res))
	}
	rc.metrics["repos_checked"] = len(repos)
	rc.metrics["evidence_note"] = strings.Join(notes, "; ")
	return nil
}

// checkNote says what a passed check went through and whether it read the
// stored file contents.
func checkNote(kind string, res backup.CheckResult) string {
	count := fmt.Sprintf("%d %s", res.Verified, res.Units)
	switch res.Verified {
	case -1:
		count = "an unknown number of " + res.Units
	case 1:
		count = strings.TrimSuffix(count, "s")
	}
	if res.DataRead {
		return fmt.Sprintf("%s checked %s and read all stored data", kind, count)
	}
	return fmt.Sprintf("%s checked %s, file contents not read", kind, count)
}

// checkFailure classifies a failed check by what the tool printed.
func checkFailure(ctx context.Context, row store.BackupRepo, repo *backup.Repo, out string, err error) error {
	if ctx.Err() != nil {
		return failf(FailBudget, "budget exceeded during check")
	}
	// Read as printed: a password can be a word of the message.
	out = truncate(out, maxStepOutput)
	if lost := lostData(out); lost != "" {
		return failf(FailIntegrity, "repo %s failed integrity check: %v: %s", row.ID, err, truncate(repo.Scrub(lost), 500))
	}
	if problem := accessProblem(row.URI, out); problem != "" {
		return failf(FailRepoUnreachable, "repo %s: %s", row.ID, repo.Scrub(problem))
	}
	if unreachable(out) {
		return failf(FailRepoUnreachable, "repo %s unreachable: %v", row.ID, err)
	}
	return failf(FailIntegrity, "repo %s failed integrity check: %v", row.ID, err)
}

// --- L2: verified sample restore ---------------------------------------

func (e *Engine) runL2(ctx context.Context, rc *runContext) error {
	subjects, err := e.confirmedSubjects(rc.service.ID)
	if err != nil {
		return failf(FailInternal, "resolve mappings: %v", err)
	}
	if len(subjects) == 0 {
		return failf(FailSnapshotMissing, "service %s has no confirmed backup mapping", rc.service.Name)
	}
	var totalBytes, totalMS int64
	restoredFiles := 0
	for _, subj := range subjects {
		row, err := e.st.BackupRepoByID(subj.RepoID)
		if err != nil || row == nil {
			return failf(FailInternal, "repo %s not found", subj.RepoID)
		}
		runner, err := rc.tools.Open(row.Kind)
		if err != nil {
			return failf(FailInternal, "%v", err)
		}
		repo, err := e.openRepo(*row, rc.evidence)
		if err != nil {
			return failf(FailRepoUnreachable, "credentials: %v", err)
		}

		snap, err := e.chooseSnapshot(rc, subj)
		if err != nil {
			return failf(FailSnapshotMissing, "no snapshot covers %s: %v", subj.Path, err)
		}
		snapID, snapBytes := snap.id, snap.bytes

		entries, err := runner.Ls(ctx, *repo, snapID, 5000)
		rc.evidence.Step("ls", fmt.Sprintf("list snapshot %s (max 5000 entries)", snapID), fmt.Sprintf("%d files seen", len(entries)), err)
		if err != nil {
			return failf(listFailure(err), "%s ls: %v", kindName(*row), err)
		}
		if len(entries) == 0 {
			return failf(FailSnapshotMissing, "snapshot %s lists no files under %s", snapID, subj.Path)
		}

		sample := pickSample(entries, rc.budgets.SampleFiles)
		var includes []string
		var sampleBytes int64
		for _, s := range sample {
			includes = append(includes, s.Path)
			sampleBytes += s.Size
		}
		if quota := rc.budgets.MaxScratchMB * 1024 * 1024; sampleBytes > quota {
			return failf(FailBudget, "sample (%d bytes) exceeds scratch quota (%d bytes)", sampleBytes, quota)
		}

		target := filepath.Join(rc.workspace, "restore-"+shortSnap(snapID))
		start := time.Now()
		summary, err := runner.Restore(ctx, *repo, snapID, includes, target)
		elapsed := time.Since(start)
		detail := fmt.Sprintf("restore %d sampled files from %s", len(includes), snapID)
		if summary != nil {
			rc.evidence.Step("restore", detail,
				fmt.Sprintf("restored %d files, %d bytes, in %s (checked against the repository)",
					summary.FilesRestored, summary.BytesRestored, elapsed.Round(time.Millisecond)), err)
		} else {
			rc.evidence.Step("restore", detail, "", err)
		}
		if err != nil {
			if ctx.Err() != nil {
				return failf(FailBudget, "budget exceeded during restore")
			}
			return failf(FailRestore, "sample restore failed: %v", err)
		}

		totalBytes += summary.BytesRestored
		totalMS += elapsed.Milliseconds()
		restoredFiles += int(summary.FilesRestored)

		if snapBytes > 0 && summary.BytesRestored > 0 && elapsed > 0 {
			throughput := float64(summary.BytesRestored) / elapsed.Seconds()
			estimate := time.Duration(float64(snapBytes)/throughput) * time.Second
			rc.metrics["throughput_bytes_per_s"] = int64(throughput)
			rc.metrics["full_restore_estimate_s"] = int64(estimate.Seconds())
			rc.evidence.Step("extrapolate",
				fmt.Sprintf("snapshot holds ~%d bytes", snapBytes),
				fmt.Sprintf("measured %s/s → full restore ≈ %s", humanBytes(int64(throughput)), estimate.Round(time.Second)), nil)
		}
	}
	rc.metrics["files_restored"] = restoredFiles
	rc.metrics["bytes_restored"] = totalBytes
	rc.metrics["restore_ms"] = totalMS
	return nil
}

// pickSample selects the newest files plus a random spread: recency
// catches "backups silently stopped including new data", randomness
// catches bit-rot in the long tail.
func pickSample(entries []backup.LsEntry, n int) []backup.LsEntry {
	if len(entries) <= n {
		return entries
	}
	sorted := make([]backup.LsEntry, len(entries))
	copy(sorted, entries)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].MTime.After(sorted[j].MTime) })

	newest := n / 2
	if newest == 0 {
		newest = 1
	}
	sample := sorted[:newest]
	rest := sorted[newest:]
	rand.Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
	sample = append(sample, rest[:min(n-newest, len(rest))]...)
	return sample
}

// --- shared helpers -----------------------------------------------------

func (e *Engine) confirmedSubjects(serviceID string) ([]mapping.Subject, error) {
	rows, err := e.st.ListMappings(store.MappingFilter{ServiceID: serviceID, Statuses: []string{"confirmed"}})
	if err != nil {
		return nil, err
	}
	var out []mapping.Subject
	for _, m := range rows {
		if subj, err := mapping.ParseSubject(m.Subject); err == nil {
			out = append(out, subj)
		}
	}
	return out, nil
}

func (e *Engine) mappedRepos(serviceID string) ([]store.BackupRepo, error) {
	subjects, err := e.confirmedSubjects(serviceID)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []store.BackupRepo
	for _, subj := range subjects {
		if seen[subj.RepoID] {
			continue
		}
		seen[subj.RepoID] = true
		row, err := e.st.BackupRepoByID(subj.RepoID)
		if err != nil {
			return nil, err
		}
		if row != nil {
			out = append(out, *row)
		}
	}
	return out, nil
}

// openRepo decrypts credentials and registers them with the evidence
// recorder so they can never appear in a transcript.
func (e *Engine) openRepo(row store.BackupRepo, ev *Recorder) (*backup.Repo, error) {
	repo := &backup.Repo{URI: row.URI, Env: map[string]string{}}
	defer func() {
		for _, s := range repo.Secrets() {
			ev.AddSecret(s)
		}
	}()
	ct, found, err := e.st.Secret(row.PasswordSecret)
	if err != nil {
		return nil, err
	}
	if found {
		pw, err := e.box.Decrypt(ct)
		if err != nil {
			return nil, fmt.Errorf("decrypt password: %w", err)
		}
		repo.Password = string(pw)
		ev.AddSecret(repo.Password)
	}
	for _, name := range row.EnvKeys {
		ct, found, err := e.st.Secret(row.SecretKeyPrefix() + "env." + name)
		if err != nil || !found {
			continue
		}
		val, err := e.box.Decrypt(ct)
		if err != nil {
			continue
		}
		repo.Env[name] = string(val)
		ev.AddSecret(string(val))
	}
	return repo, nil
}

// newestCoveringSnapshot finds the newest snapshot whose paths cover the
// subject path, returning its full id, approximate size, and time.
func (e *Engine) newestCoveringSnapshot(subj mapping.Subject) (string, int64, time.Time, error) {
	row, err := e.st.BackupRepoByID(subj.RepoID)
	if err != nil || row == nil {
		return "", 0, time.Time{}, fmt.Errorf("repo not found")
	}
	snaps, err := e.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindBackupSnapshot}})
	if err != nil {
		return "", 0, time.Time{}, err
	}
	prefix := resticcol.NaturalKey(*row) + "@"
	var bestID string
	var bestTime time.Time
	var bestBytes int64
	for _, snap := range snaps {
		id, ok := strings.CutPrefix(snap.NaturalKey, prefix)
		if !ok {
			continue
		}
		var attrs struct {
			Time           string   `json:"time"`
			Paths          []string `json:"paths"`
			BytesProcessed int64    `json:"bytes_processed"`
		}
		if err := json.Unmarshal(snap.Attrs, &attrs); err != nil {
			continue
		}
		if !covers(attrs.Paths, subj.Path) {
			continue
		}
		t, err := time.Parse(time.RFC3339, attrs.Time)
		if err != nil {
			continue
		}
		if t.After(bestTime) {
			bestTime, bestID, bestBytes = t, id, attrs.BytesProcessed
		}
	}
	if bestID == "" {
		return "", 0, time.Time{}, fmt.Errorf("no covering snapshot")
	}
	return bestID, bestBytes, bestTime, nil
}

// covers reports whether a snapshot of paths holds path, or a part of it.
func covers(paths []string, path string) bool {
	return slices.ContainsFunc(paths, func(p string) bool {
		return p == path || strings.HasPrefix(path, p+"/") || strings.HasPrefix(p, path+"/")
	})
}

// newestCovering returns the newest of snaps that covers path, or nil.
func newestCovering(snaps []backup.Snapshot, path string) *backup.Snapshot {
	var newest *backup.Snapshot
	for i, s := range snaps {
		if covers(s.Paths, path) && (newest == nil || s.Time.After(newest.Time)) {
			newest = &snaps[i]
		}
	}
	return newest
}

// kindName names a repository's tool in transcripts.
func kindName(row store.BackupRepo) string {
	if row.Kind == "" {
		return backup.KindRestic
	}
	return row.Kind
}

// unreachable reads a tool's check output for signs that the repository
// could not be opened at all, as opposed to found damaged.
func unreachable(out string) bool {
	lower := strings.ToLower(out)
	for _, sign := range []string{"wrong password", "invalid repository password", "passphrase supplied", "incorrect",
		"unable to open", "does not exist", "connection", "repository not found", "no such file"} {
		if strings.Contains(lower, sign) {
			return true
		}
	}
	return false
}

var (
	// deniedPath finds the path in a Go or a Python permission error. The
	// "Permission denied: Failed writing" of borg is a warning, and matches
	// neither.
	deniedPath = regexp.MustCompile(`(?:open|stat|lstat|readdir) (\S[^\n]*?): permission denied|PermissionError: \[Errno 13\] Permission denied: '([^'\n]+)'`)
	// damageFound matches what the tools print about bytes they did read.
	damageFound = regexp.MustCompile(`(?i)invalid data returned|ciphertext verification failed|data integrity error|error decrypting|invalid checksum|missing blob`)
)

// lostFile matches a line about a file that the repository should hold and
// that is absent or cut short.
var lostFile = regexp.MustCompile(`(?m)^.*(?:` +
	`pack [0-9a-f]{64}: (?:does not exist|unexpected file size)` +
	`|<data/[0-9a-f]+>.*(?:no such file|does not exist|file is too short)` +
	`|FileNotFoundError: .*/data(?:/\d+)*'` +
	`|Inconsistency detected` +
	`|out of bounds of its pack blob` +
	`|missing blob|BLOB not found).*$`)

// lostData returns the first line of a tool's output that shows a lost
// file. It is empty when restic could not list the packs: it then reports
// all of them as absent.
func lostData(out string) string {
	if strings.Contains(out, "List(data) failed") {
		return ""
	}
	return strings.TrimSpace(lostFile.FindString(out))
}

// listFailure tells a repository that cannot be read from one whose
// content could not be listed because files are lost or damaged.
func listFailure(err error) string {
	if lostData(err.Error()) != "" || damageFound.MatchString(err.Error()) {
		return FailIntegrity
	}
	return FailRepoUnreachable
}

// accessProblem explains a failed check that a refused read or a read-only
// mount cut short. It is empty when the output shows neither, or shows
// damage too.
func accessProblem(uri, out string) string {
	if damageFound.MatchString(out) {
		return ""
	}
	m := deniedPath.FindStringSubmatch(out)
	switch {
	case m != nil:
		who := "the account Refloat uses for this repository"
		for _, prefix := range []string{"filesystem:", "local:", "file://"} {
			uri = strings.TrimPrefix(uri, prefix)
		}
		if filepath.IsAbs(uri) {
			who = fmt.Sprintf("the user Refloat runs as (uid %d, gid %d)", os.Getuid(), os.Getgid())
		}
		return fmt.Sprintf("%s may not read %s, so the check could not finish. This is not a sign of damage. "+
			"Do not repair the repository: give that user read access to all of its files, again after each backup "+
			"(docs/backup-tools.md, \"Local repositories\")", who, m[1]+m[2])
	case strings.Contains(out, "Read-only file system"):
		return "borg check has to open the repository's config for writing, and the repository is mounted read-only. " +
			"Do not repair the repository: mount it without :ro, and let the file permissions keep Refloat from writing " +
			"(docs/backup-tools.md, \"Local repositories\")"
	}
	return ""
}

func humanBytes(n int64) string {
	switch {
	case n > 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n > 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n > 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// shortSnap returns the first 8 characters of a snapshot ID, or the whole
// ID when it is shorter (a borg ID is the archive name).
func shortSnap(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
