// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

// mapRepo maps the harness's service to a repository at uri, in place of
// the one it has, and gives it the harness's stored password.
func (h *harness) mapRepo(t *testing.T, kind, uri, password string) store.BackupRepo {
	t.Helper()
	if err := h.st.DeleteBackupRepo(h.repoID); err != nil {
		t.Fatal(err)
	}
	repo, err := h.st.CreateBackupRepo(kind, uri, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := h.box.Encrypt([]byte(password))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.PutSecret(repo.PasswordSecret, ct); err != nil {
		t.Fatal(err)
	}
	if err := h.st.CreateAssertedMapping(h.svcID, "backup_path", mapping.Subject{RepoID: repo.ID, Path: "/srv/app"}.String(), "test fixture"); err != nil {
		t.Fatal(err)
	}
	h.repoID = repo.ID
	return repo
}

func assertNoSecrets(t *testing.T, what, text string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if strings.Contains(text, s) {
			t.Errorf("%s: %q is in %s", what, s, text)
		}
	}
}

// TestL1HoldsNoAddressPassword checks a repository whose address holds a
// password, with the real restic, which prints the address and names a part
// of the password as the port.
func TestL1HoldsNoAddressPassword(t *testing.T) {
	h := newHarness(t, "correct-repo-password", nil)
	h.mapRepo(t, backup.KindRestic, "rest:http://bob:firstpart/secondpart@127.0.0.1:1/x", "repo-passphrase")
	run := h.runDrill(t, 1)
	if run.Status != "failed" {
		t.Fatalf("L1 = %s; want failed", run.Status)
	}
	transcript := transcriptOf(t, run)
	if !strings.Contains(transcript, "[REDACTED]@127.0.0.1:1") {
		t.Fatalf("restic did not print the address: %s", transcript)
	}
	assertNoSecrets(t, "transcript", transcript, "firstpart", "secondpart")
	assertNoSecrets(t, "summary", run.Summary, "firstpart", "secondpart")
}

// TestL1OutputCutInsideASecret prints a password across the length at which
// the transcript cuts a tool's output.
func TestL1OutputCutInsideASecret(t *testing.T) {
	for _, kind := range backup.Kinds {
		t.Run(kind, func(t *testing.T) {
			h := newHarness(t, "correct-repo-password", nil)
			bin := filepath.Join(h.dir, "tool")
			script := "#!/bin/sh\ncase \"$*\" in *connect*) exit 0 ;; esac\n" +
				"head -c 3990 /dev/zero | tr '\\0' x\necho CUTPASSPHRASE-IN-TWO\nexit 1\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			key := "backup." + kind
			if kind == backup.KindRestic {
				key = "collector.restic"
			}
			if err := h.st.PutSetting(key, map[string]string{"path": bin}); err != nil {
				t.Fatal(err)
			}
			h.engine.SetTools(tools.New(h.st, filepath.Join(h.dir, "fresh")))
			h.mapRepo(t, kind, "/srv/repo", "CUTPASSPHRASE-IN-TWO")
			transcript := transcriptOf(t, h.runDrill(t, 1))
			if !strings.Contains(transcript, "xxxx") {
				t.Fatalf("the tool's output is not in the transcript: %s", transcript)
			}
			assertNoSecrets(t, "transcript", transcript, "CUTPASS")
		})
	}
}

// TestL1ClassifiesBeforeRedaction uses a wrong password that is a word of
// the message restic refuses it with.
func TestL1ClassifiesBeforeRedaction(t *testing.T) {
	h := newHarness(t, "password", nil)
	run := h.runDrill(t, 1)
	if run.Status != "failed" || run.FailureKind != FailRepoUnreachable {
		t.Fatalf("L1 = %s/%s; want failed/%s (%s)", run.Status, run.FailureKind, FailRepoUnreachable, run.Summary)
	}
	if transcript := transcriptOf(t, run); !strings.Contains(transcript, "wrong [REDACTED]") {
		t.Errorf("transcript lacks the redacted message: %s", transcript)
	}
}

func TestStepRedactsBeforeCutting(t *testing.T) {
	rec, err := newRecorder(t.TempDir(), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	rec.AddSecret("first")
	rec.AddSecret("first/second")
	rec.Step("check", "of first/second", strings.Repeat("x", 3997)+"first/second", nil)
	bundle, err := rec.Close()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ReadBundleFile(bundle, "transcript.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"of [REDACTED]"`) || strings.Contains(string(raw), "xfir") {
		t.Errorf("transcript = %s", raw)
	}
}
