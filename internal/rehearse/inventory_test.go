// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/borg"
	"github.com/aimd54/refloat/internal/kopia"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/restic"
)

func TestBackendEnv(t *testing.T) {
	got := backendEnv([]string{
		"AWS_ACCESS_KEY_ID=AKIAEXAMPLE", "B2_ACCOUNT_KEY=b2key", "SSH_AUTH_SOCK=/run/agent.sock",
		"RESTIC_PASSWORD=never-copied", "RESTIC_REPOSITORY=/srv/restic", "HOME=/root", "AWS_EMPTY=",
		"BORG_RSH=ssh -i /root/.ssh/backup", "BORG_PASSPHRASE=never-copied", "KOPIA_PASSWORD=never-copied",
	})
	want := map[string]string{"AWS_ACCESS_KEY_ID": "AKIAEXAMPLE", "B2_ACCOUNT_KEY": "b2key", "SSH_AUTH_SOCK": "/run/agent.sock",
		"BORG_RSH": "ssh -i /root/.ssh/backup"}
	if len(got) != len(want) {
		t.Fatalf("backendEnv = %v; want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q; want %q", k, got[k], v)
		}
	}
}

func TestRegisterReposEncryptsCredentials(t *testing.T) {
	ws := testWorkspace(t)

	env := map[string]string{"AWS_SECRET_ACCESS_KEY": "s3-secret"}
	if err := registerRepos(ws, backup.KindKopia, []string{"/srv/kopia-a", "s3:s3.example.com/b"}, "repo-pw", env); err != nil {
		t.Fatal(err)
	}
	repos, err := ws.st.ListBackupRepos()
	if err != nil || len(repos) != 2 {
		t.Fatalf("repos = %+v, %v; want 2", repos, err)
	}
	for _, r := range repos {
		if r.Kind != backup.KindKopia {
			t.Errorf("%s kind = %q; want kopia", r.URI, r.Kind)
		}
		if len(r.EnvKeys) != 1 || r.EnvKeys[0] != "AWS_SECRET_ACCESS_KEY" {
			t.Errorf("%s env keys = %v", r.URI, r.EnvKeys)
		}
		ct, found, err := ws.st.Secret(r.PasswordSecret)
		if err != nil || !found {
			t.Fatalf("%s: no stored password (%v)", r.URI, err)
		}
		if strings.Contains(string(ct), "repo-pw") {
			t.Fatalf("%s: password stored in clear", r.URI)
		}
		pw, err := ws.box.Decrypt(ct)
		if err != nil || string(pw) != "repo-pw" {
			t.Errorf("%s: decrypted password = %q, %v", r.URI, pw, err)
		}
		ct, found, err = ws.st.Secret(r.SecretKeyPrefix() + "env.AWS_SECRET_ACCESS_KEY")
		if err != nil || !found {
			t.Fatalf("%s: no stored backend env (%v)", r.URI, err)
		}
		if v, err := ws.box.Decrypt(ct); err != nil || string(v) != "s3-secret" {
			t.Errorf("%s: decrypted env = %q, %v", r.URI, v, err)
		}
	}
}

// testRepo creates a repository of kind with one snapshot of each dir,
// made by the tool itself, and returns its path. A missing tool skips
// the test, or fails it when REFLOAT_E2E=1.
func testRepo(t *testing.T, kind, password string, dirs ...string) string {
	t.Helper()
	var bin string
	var err error
	switch kind {
	case backup.KindRestic:
		bin, err = restic.ResolveBinary("")
	case backup.KindBorg:
		bin, err = borg.ResolveBinary("")
	case backup.KindKopia:
		bin, err = kopia.ResolveBinary("")
	default:
		t.Fatalf("unknown kind %q", kind)
	}
	if err != nil {
		missingDep(t, "%s unavailable (run `make tools`): %v", kind, err)
	}
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	run := func(env []string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", kind, args, err, out)
		}
	}
	switch kind {
	case backup.KindRestic:
		env := []string{"RESTIC_REPOSITORY=" + repo, "RESTIC_PASSWORD=" + password,
			"RESTIC_CACHE_DIR=" + filepath.Join(base, "cache")}
		run(env, "init")
		for _, d := range dirs {
			run(env, "backup", d)
		}
	case backup.KindBorg:
		env := []string{"BORG_PASSPHRASE=" + password, "BORG_BASE_DIR=" + filepath.Join(base, "borg")}
		run(env, "init", "--encryption=repokey", repo)
		for i, d := range dirs {
			run(env, "create", fmt.Sprintf("%s::a%d", repo, i), d)
		}
	case backup.KindKopia:
		env := []string{"KOPIA_PASSWORD=" + password, "KOPIA_CHECK_FOR_UPDATES=false",
			"KOPIA_LOG_DIR=" + filepath.Join(base, "logs")}
		cfg := "--config-file=" + filepath.Join(base, "writer.config")
		run(env, cfg, "repository", "create", "filesystem", "--path", repo,
			"--cache-directory="+filepath.Join(base, "cache"))
		for _, d := range dirs {
			run(env, cfg, "snapshot", "create", d)
		}
	}
	return repo
}

func TestInventoryMakesSnapshotPathsMappable(t *testing.T) {
	for _, kind := range backup.Kinds {
		t.Run(kind, func(t *testing.T) {
			data := filepath.Join(t.TempDir(), "appdata")
			if err := os.MkdirAll(data, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(data, "a.txt"), []byte("hello"), 0o644); err != nil {
				t.Fatal(err)
			}
			repo := testRepo(t, kind, "correct-pw", data)

			ws := testWorkspace(t)
			log := slog.New(slog.DiscardHandler)

			if err := inventory(context.Background(), ws, kind, []string{repo}, "correct-pw", nil, log); err != nil {
				t.Fatal(err)
			}
			repos, err := ws.st.ListBackupRepos()
			if err != nil || len(repos) != 1 || repos[0].Kind != kind {
				t.Fatalf("repos = %+v, %v; want 1 of kind %s", repos, err, kind)
			}
			subjects, err := mapping.New(ws.st, ws.g, log).SnapshotSubjects()
			if err != nil {
				t.Fatal(err)
			}
			want := mapping.Subject{RepoID: repos[0].ID, Path: data}
			if len(subjects) != 1 || subjects[0] != want {
				t.Errorf("SnapshotSubjects = %+v; want [%+v]", subjects, want)
			}
		})
	}
}

func TestInventoryWrongPasswordFails(t *testing.T) {
	for _, kind := range backup.Kinds {
		t.Run(kind, func(t *testing.T) {
			repo := testRepo(t, kind, "correct-pw", t.TempDir())

			ws := testWorkspace(t)

			err := inventory(context.Background(), ws, kind, []string{repo}, "wrong-pw", nil, slog.New(slog.DiscardHandler))
			if err == nil || !strings.Contains(err.Error(), "inventory the "+kind+" repositories") {
				t.Fatalf("err = %v; want an inventory error", err)
			}
			if strings.Contains(err.Error(), "wrong-pw") {
				t.Fatal("error leaks the password")
			}
		})
	}
}
