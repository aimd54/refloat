// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/restic"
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

// resticDataPack returns the path in the repository of the pack that holds
// file contents, which "restic check" does not open.
func resticDataPack(t *testing.T, h *harness) string {
	t.Helper()
	for id := range strings.FieldsSeq(string(h.writer(t, backup.KindRestic, "list", "index", "--no-lock"))) {
		var index struct {
			Packs []struct {
				ID    string
				Blobs []struct{ Type string }
			}
		}
		if err := json.Unmarshal(h.writer(t, backup.KindRestic, "cat", "index", id, "--no-lock"), &index); err != nil {
			t.Fatal(err)
		}
		for _, p := range index.Packs {
			if p.Blobs[0].Type == "data" {
				return filepath.Join("data", p.ID[:2], p.ID)
			}
		}
	}
	t.Fatal("no pack of file data")
	return ""
}

func TestL1UnreadableFileIsNotDamage(t *testing.T) {
	for _, tc := range []struct{ name, kind, file string }{
		{"restic index", backup.KindRestic, "index/*"},
		{"restic snapshot", backup.KindRestic, "snapshots/*"},
		{"restic pack folder", backup.KindRestic, "data"},
		{"restic pack subfolder", backup.KindRestic, "data/*"},
		{"restic pack of file data", backup.KindRestic, "data pack"},
		{"borg segment", backup.KindBorg, "data/0/?"},
		{"kopia index", backup.KindKopia, "x*/*/*.f"},
		{"kopia index folder", backup.KindKopia, "x*"},
		{"kopia pack of file data", backup.KindKopia, "p*/*/*.f"},
		{"kopia pack folder", backup.KindKopia, "p*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := harnessFor(t, tc.kind)
			// kopia goes on trying to list a folder it may not read.
			h.engine.listTimeout = 3 * time.Second
			file := tc.file
			if file == "data pack" {
				file = resticDataPack(t, h)
			}
			name := repoFile(t, h, file)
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
		{"kopia check, index", backup.KindKopia, "x*/*/*.f", 1, `the index lists no content`},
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

func TestL1TruncatedPackIsIntegrityError(t *testing.T) {
	for _, kind := range backup.Kinds {
		t.Run(kind, func(t *testing.T) {
			h := harnessFor(t, kind)
			var name string
			switch kind {
			case backup.KindRestic:
				name = repoFile(t, h, resticDataPack(t, h))
			case backup.KindBorg:
				name = largestSegment(t, h)
			case backup.KindKopia:
				name = repoFile(t, h, "p*/*/*.f")
			}
			info, err := os.Stat(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(name, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(name, info.Size()/2); err != nil {
				t.Fatal(err)
			}
			run := h.runDrill(t, 1)
			if run.Status != "failed" || run.FailureKind != FailIntegrity {
				t.Fatalf("L1 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailIntegrity, run.Summary)
			}
		})
	}
}

// largestSegment is the borg segment that holds the backed-up files.
func largestSegment(t *testing.T, h *harness) string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(h.dir, "repo", "data/0/*"))
	if err != nil {
		t.Fatal(err)
	}
	var largest string
	var size int64
	for _, name := range found {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > size {
			largest, size = name, info.Size()
		}
	}
	return largest
}

// The collector and earlier drills leave kopia's cache full: the check has
// to read the index from the repository all the same.
func TestL1KopiaReadsTheRepositoryNotItsCache(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		breakFile  func(t *testing.T, name string)
	}{
		{"corrupt", FailIntegrity, corrupt},
		{"unreadable", FailRepoUnreachable, func(t *testing.T, name string) {
			if err := os.Chmod(name, 0); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if os.Getuid() == 0 {
				t.Skip("root reads every file whatever its mode")
			}
			h := newToolHarness(t, backup.KindKopia, repoPassword)
			if run := h.runDrill(t, 1); run.Status != "passed" {
				t.Fatalf("L1 on the sound repository = %s: %s", run.Status, run.Summary)
			}
			tc.breakFile(t, repoFile(t, h, "x*/*/*.f"))
			run := h.runDrill(t, 1)
			if run.Status != "failed" || run.FailureKind != tc.want {
				t.Fatalf("L1 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, tc.want, run.Summary)
			}
			if left, err := filepath.Glob(filepath.Join(h.dir, "refloat", "kopia", "check-*")); err != nil || len(left) != 0 {
				t.Errorf("the check left its cache behind: %v, %v", left, err)
			}
		})
	}
}

func TestL1WithoutTheMappedSnapshot(t *testing.T) {
	for _, kind := range backup.Kinds {
		for _, others := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s, %d other snapshots", kind, others), func(t *testing.T) {
				h := kindHarness(t, kind)
				if others > 0 {
					other := filepath.Join(h.dir, "lab", "other")
					if err := os.MkdirAll(other, 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(other, "file"), []byte("another app"), 0o644); err != nil {
						t.Fatal(err)
					}
					h.backUp(t, kind, other)
				}
				mapped := filepath.Join(h.dir, "lab", "appdata")
				switch kind {
				case backup.KindRestic:
					h.writer(t, kind, "forget", "--unsafe-allow-remove-all", "--path", mapped, "--prune")
				case backup.KindBorg:
					h.remove(t, kind, "app")
				case backup.KindKopia:
					h.writer(t, kind, "snapshot", "delete", "--all-snapshots-for-source", mapped, "--delete")
				}
				run := h.runDrill(t, 1)
				if run.Status != "failed" || run.FailureKind != FailSnapshotMissing {
					t.Fatalf("L1 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailSnapshotMissing, run.Summary)
				}
				if want := fmt.Sprintf("no snapshot of %s among the %d it lists", mapped, others); !strings.Contains(run.Summary, want) {
					t.Errorf("summary lacks %q: %s", want, run.Summary)
				}
			})
		}
	}
}

func TestL1SaysWhatItVerified(t *testing.T) {
	for kind, want := range map[string]struct{ note, opened, files string }{
		backup.KindRestic: {"restic checked 1 snapshot, file contents not read", `opened (\d+) packs`, "data/*/*"},
		backup.KindBorg:   {"borg checked 1 archive and read all stored data", "", ""},
		// Ten files and their directory.
		backup.KindKopia: {"kopia checked 11 objects, file contents not read", `opened (\d+) files`, "[a-z]*/*/*.f"},
	} {
		t.Run(kind, func(t *testing.T) {
			h := kindHarness(t, kind)
			run := h.runDrill(t, 1)
			if run.Status != "passed" || !strings.HasSuffix(run.Summary, "; "+want.note) {
				t.Errorf("L1 = %s: %q; want a pass that ends with %q", run.Status, run.Summary, want.note)
			}
			var m struct {
				Note string `json:"evidence_note"`
			}
			if err := json.Unmarshal(run.Metrics, &m); err != nil || m.Note != want.note {
				t.Errorf("evidence_note = %q, %v; want %q", m.Note, err, want.note)
			}
			transcript := transcriptOf(t, run)
			if s := "newest snapshot of " + filepath.Join(h.dir, "lab", "appdata"); !strings.Contains(transcript, s) {
				t.Errorf("transcript lacks %q", s)
			}
			if want.opened == "" {
				return
			}
			stored, err := filepath.Glob(filepath.Join(h.dir, "repo", want.files))
			if err != nil {
				t.Fatal(err)
			}
			top, err := filepath.Glob(filepath.Join(h.dir, "repo", "*.f"))
			if err != nil {
				t.Fatal(err)
			}
			got := regexp.MustCompile(want.opened).FindStringSubmatch(transcript)
			if n := len(stored) + len(top); n == 0 || got == nil || got[1] != fmt.Sprint(n) {
				t.Errorf("transcript says %v; want %d files opened", got, n)
			}
		})
	}
}

// A restic whose check exits 0 with an output of its own.
func TestL1NeedsACheckThatWentThroughSomething(t *testing.T) {
	bin, err := restic.ResolveBinary("")
	if err != nil {
		t.Skipf("restic unavailable: %v", err)
	}
	for _, tc := range []struct{ output, status, kind, summary string }{
		{"[0:00] 0 snapshots", "failed", FailIntegrity, "went through 0 snapshots, though the repository lists 1"},
		{"no errors were found", "passed", "", "an unknown number of snapshots"},
	} {
		h := newHarness(t, repoPassword, nil)
		wrapper := filepath.Join(h.dir, "restic-wrapper")
		script := fmt.Sprintf("#!/bin/sh\n[ \"$2\" = check ] && echo '%s' && exit 0\nexec '%s' \"$@\"\n", tc.output, bin)
		if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := h.st.PutSetting("collector.restic", map[string]string{"path": wrapper}); err != nil {
			t.Fatal(err)
		}
		h.engine.SetTools(tools.New(h.st, h.dir))
		run := h.runDrill(t, 1)
		if run.Status != tc.status || run.FailureKind != tc.kind || !strings.Contains(run.Summary, tc.summary) {
			t.Errorf("check says %q: L1 = %s/%s %q; want %s/%s with %q", tc.output, run.Status, run.FailureKind, run.Summary, tc.status, tc.kind, tc.summary)
		}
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
