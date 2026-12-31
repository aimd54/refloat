// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tools"
)

const repoPassword = "correct-repo-password"

func harnessFor(t *testing.T, kind string) *harness {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root reads every file whatever its mode")
	}
	if kind == backup.KindRestic {
		return newHarness(t, repoPassword, nil)
	}
	h := newToolHarness(t, kind, repoPassword)
	// A new data directory: kopia would answer from the indexes that the
	// collector left in its cache.
	h.engine.SetTools(tools.New(h.st, filepath.Join(h.dir, "fresh")))
	return h
}

// repoFile returns the last file of the harness's repository that matches
// one of the glob patterns.
func repoFile(t *testing.T, h *harness, patterns ...string) string {
	t.Helper()
	for _, p := range patterns {
		if found, err := filepath.Glob(filepath.Join(h.dir, "repo", p)); err == nil && len(found) > 0 {
			return found[len(found)-1]
		}
	}
	t.Fatalf("no repository file matches %v", patterns)
	return ""
}

// firstSegment is the oldest borg segment, which holds data.
func firstSegment(t *testing.T, h *harness) string {
	return repoFile(t, h, "data/0/0", "data/0/1")
}

func corrupt(t *testing.T, name string) {
	t.Helper()
	if err := os.Chmod(name, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(raw) / 2; i < len(raw) && i < len(raw)/2+8; i++ {
		raw[i] ^= 0xff
	}
	if err := os.WriteFile(name, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestL1UnreadableFileIsNotDamage(t *testing.T) {
	for _, tc := range []struct{ name, kind, file string }{
		{"restic index", backup.KindRestic, "index/*"},
		{"restic snapshot", backup.KindRestic, "snapshots/*"},
		{"restic pack folder", backup.KindRestic, "data"},
		{"restic pack subfolder", backup.KindRestic, "data/*"},
		{"borg segment", backup.KindBorg, "data/0/?"},
		{"kopia index", backup.KindKopia, "x*/*/*.f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := harnessFor(t, tc.kind)
			name := repoFile(t, h, tc.file)
			if err := os.Chmod(name, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(name, 0o700) })
			run := h.runDrill(t, 1)
			if run.Status != "failed" || run.FailureKind != FailRepoUnreachable {
				t.Fatalf("L1 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailRepoUnreachable, run.Summary)
			}
			for _, want := range []string{name, "may not read", "Do not repair"} {
				if !strings.Contains(run.Summary, want) {
					t.Errorf("summary lacks %q: %s", want, run.Summary)
				}
			}
		})
	}
}

func TestL1DamageIsIntegrityError(t *testing.T) {
	for _, tc := range []struct{ kind, file string }{
		{backup.KindRestic, "index/*"},
		{backup.KindBorg, ""},
		{backup.KindKopia, "x*/*/*.f"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			h := harnessFor(t, tc.kind)
			if tc.kind == backup.KindBorg {
				corrupt(t, firstSegment(t, h))
			} else {
				corrupt(t, repoFile(t, h, tc.file))
			}
			run := h.runDrill(t, 1)
			if run.Status != "failed" || run.FailureKind != FailIntegrity {
				t.Fatalf("L1 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailIntegrity, run.Summary)
			}
		})
	}
}

// removeFiles deletes every repository file that matches the pattern.
func removeFiles(t *testing.T, h *harness, pattern string) {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(h.dir, "repo", pattern))
	if err != nil || len(found) == 0 {
		t.Fatalf("no repository file matches %s (%v)", pattern, err)
	}
	for _, name := range found {
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLostPackIsIntegrityError(t *testing.T) {
	for _, tc := range []struct {
		name, kind, files string
		level             int
		names             string // pattern for the lost file in the summary
	}{
		{"restic check", backup.KindRestic, "data/*/*", 1, `pack [0-9a-f]{64}: does not exist`},
		{"restic list", backup.KindRestic, "data/*/*", 2, `<data/[0-9a-f]+>`},
		{"borg check", backup.KindBorg, "data/0/*", 1, `borg check`},
		{"borg list", backup.KindBorg, "data/0/*", 2, `Inconsistency detected`},
		{"kopia check, data", backup.KindKopia, "p*/*/*.f", 1, `missing blob p`},
		{"kopia check, metadata", backup.KindKopia, "q*/*/*.f", 1, `blob with ID q[^ ]+: BLOB not found`},
		{"kopia list", backup.KindKopia, "q*/*/*.f", 2, `BLOB not found`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := harnessFor(t, tc.kind)
			removeFiles(t, h, tc.files)
			if err := os.RemoveAll(filepath.Join(h.dir, "restic-cache")); err != nil {
				t.Fatal(err)
			}
			run := h.runDrill(t, tc.level)
			if run.Status != "failed" || run.FailureKind != FailIntegrity {
				t.Fatalf("L%d = %s/%s; want failed/%s (%s)", tc.level, run.Status, run.FailureKind, FailIntegrity, run.Summary)
			}
			if !regexp.MustCompile(tc.names).MatchString(run.Summary) {
				t.Errorf("summary does not name what is lost (%s): %s", tc.names, run.Summary)
			}
		})
	}
}

// borg reports "Permission denied" for its own writes on a repository it
// may only read, and carries on with the check.
func TestL1BorgWithoutWriteAccess(t *testing.T) {
	for _, damaged := range []bool{false, true} {
		h := harnessFor(t, backup.KindBorg)
		if damaged {
			corrupt(t, firstSegment(t, h))
		}
		repo := filepath.Join(h.dir, "repo")
		if err := os.Chmod(repo, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(repo, 0o700) })
		run := h.runDrill(t, 1)
		transcript, err := ReadBundleFile(run.EvidencePath, "transcript.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(transcript), "Permission denied: Failed writing") {
			t.Fatal("borg did not try to write: the case is not exercised")
		}
		wantStatus, wantKind := "passed", ""
		if damaged {
			wantStatus, wantKind = "failed", FailIntegrity
		}
		if run.Status != wantStatus || run.FailureKind != wantKind {
			t.Errorf("damaged=%v: L1 = %s/%s; want %s/%s (%s)", damaged, run.Status, run.FailureKind, wantStatus, wantKind, run.Summary)
		}
	}
}

func TestAccessProblem(t *testing.T) {
	const local = "/srv/backups/app"
	for _, tc := range []struct{ name, uri, out, want string }{
		{"remote account", "sftp:backup@nas.internal:/app", "error: open /app/index/aa: permission denied", "account Refloat uses"},
		{"kopia prefix", "filesystem:" + local, "open " + local + "/x/n0_/aa.f: permission denied", "(uid "},
		{"borg on a read-only mount", local, "OSError: [Errno 30] Read-only file system: '/srv/backups/app/config' -> '/srv/backups/app/config.old'", "without :ro"},
		{"denied and damaged, restic", local, "error: open /r/snapshots/aa: permission denied\nerror: failed to load snapshot bb: LoadRaw(<snapshot/bb>): invalid data returned", ""},
		{"denied and damaged, borg", local, "Data integrity error: Segment entry checksum mismatch [segment 0, offset 8]\nPermissionError: [Errno 13] Permission denied: '/r/data/0/3'", ""},
		{"ssh login refused", "ssh://backup@nas.internal/./app", "Remote: Permission denied (publickey).", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := accessProblem(tc.uri, tc.out)
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Errorf("accessProblem = %q; want %q in it", got, tc.want)
			}
		})
	}
}
