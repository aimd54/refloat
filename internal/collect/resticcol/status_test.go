// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package resticcol

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

type statusEnv struct {
	st  *store.Store
	box *secret.Box
	dir string
}

func newStatusEnv(t *testing.T) statusEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _, err := secret.LoadOrCreate(filepath.Join(dir, "age.key"))
	if err != nil {
		t.Fatal(err)
	}
	return statusEnv{st, box, dir}
}

func (e statusEnv) add(t *testing.T, kind, uri, password string) store.BackupRepo {
	t.Helper()
	repo, err := e.st.CreateBackupRepo(kind, uri, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := e.box.Encrypt([]byte(password))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.PutSecret(repo.PasswordSecret, ct); err != nil {
		t.Fatal(err)
	}
	return repo
}

func (e statusEnv) status(t *testing.T, repo store.BackupRepo) store.RepoStatus {
	t.Helper()
	status, err := e.st.RepoStatus(repo.ID)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

const testPassword = "test-repo-password"

// toolCommands creates an empty repository and adds one snapshot to it.
func toolCommands(kind, dir, repo, data string) (env []string, create, snapshot [][]string) {
	env = append(os.Environ(), "HOME="+dir)
	switch kind {
	case backup.KindRestic:
		env = append(env, "RESTIC_REPOSITORY="+repo, "RESTIC_PASSWORD="+testPassword, "RESTIC_CACHE_DIR="+filepath.Join(dir, "rc"))
		return env, [][]string{{"init"}}, [][]string{{"backup", data}}
	case backup.KindBorg:
		env = append(env, "BORG_PASSPHRASE="+testPassword, "BORG_BASE_DIR="+filepath.Join(dir, "bb"))
		return env, [][]string{{"init", "-e", "repokey", repo}}, [][]string{{"create", repo + "::one", data}}
	default:
		cfg := "--config-file=" + filepath.Join(dir, "setup.config")
		env = append(env, "KOPIA_PASSWORD="+testPassword, "KOPIA_CHECK_FOR_UPDATES=false", "KOPIA_LOG_DIR="+filepath.Join(dir, "kl"))
		return env, [][]string{{cfg, "repository", "create", "filesystem", "--path", repo, "--cache-directory=" + filepath.Join(dir, "kc")}},
			[][]string{{cfg, "snapshot", "create", data}}
	}
}

// Every state a repository can be found in, with the pinned tools.
func TestRepoStatusPerTool(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads any directory")
	}
	want := map[string]map[string]string{
		backup.KindRestic: {"missing": "repository does not exist", "unreadable": "permission denied", "wrong password": "wrong password"},
		backup.KindBorg:   {"missing": "does not exist", "unreadable": "Permission denied", "wrong password": "Passphrase supplied in BORG_PASSPHRASE"},
		backup.KindKopia:  {"missing": "no such file or directory", "unreadable": "permission denied", "wrong password": "invalid repository password"},
	}
	for _, kind := range backup.Kinds {
		bin, err := backup.ResolveBinary(kind, "REFLOAT_"+strings.ToUpper(kind)+"_BIN", "")
		if err != nil {
			t.Run(kind, func(t *testing.T) { t.Skipf("run `make tools`: %v", err) })
			continue
		}
		for _, name := range []string{"missing", "unreadable", "wrong password", "empty", "good"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				t.Parallel()
				e := newStatusEnv(t)
				uri, password := filepath.Join(e.dir, "repo"), testPassword
				var cmds [][]string
				env, create, snapshot := toolCommands(kind, t.TempDir(), uri, t.TempDir())
				switch name {
				case "unreadable":
					if err := os.Mkdir(uri, 0); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(uri, 0o755) })
				case "wrong password":
					cmds, password = create, "not-the-password"
				case "empty":
					cmds = create
				case "good":
					cmds = append(create, snapshot...)
				}
				for _, args := range cmds {
					cmd := exec.Command(bin, args...)
					cmd.Env = env
					if out, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("%s %v: %v\n%s", kind, args, err, out)
					}
				}

				repo := e.add(t, kind, uri, password)
				_, runErr := New(e.st, graph.New(e.st), e.box, tools.New(e.st, e.dir).Lister, slog.New(slog.DiscardHandler)).Run(context.Background())
				got := e.status(t, repo)
				t.Logf("%+v", got)
				if got.CheckedAt == "" {
					t.Error("no time of reading")
				}
				if text, bad := want[kind][name]; bad {
					if got.OK || !strings.Contains(got.Error, text) || runErr == nil {
						t.Errorf("status %+v, run error %v; want a failure with %q", got, runErr, text)
					}
					if runErr != nil && strings.Contains(got.Error+runErr.Error(), "not-the-password") {
						t.Errorf("the password is in %q or %q", got.Error, runErr)
					}
					return
				}
				n := 0
				if name == "good" {
					n = 1
				}
				if !got.OK || got.Error != "" || got.Snapshots != n || runErr != nil {
					t.Errorf("status %+v, run error %v; want ok with %d snapshots", got, runErr, n)
				}
			})
		}
	}
}

func TestRepoStatusHoldsNoURICredentials(t *testing.T) {
	const pw = "S3cr3tPw99"
	e := newStatusEnv(t)
	tool := tools.New(e.st, e.dir)
	repos := map[string]store.BackupRepo{
		"restic": e.add(t, "restic", "rest:http://bob:"+pw+"@bad host:1/x", testPassword),
		"borg":   e.add(t, "borg", "ssh://bob:"+pw+"@127.0.0.1:1/x", testPassword),
		"kopia":  e.add(t, "kopia", "https://bob:"+pw+"@127.0.0.1:1/x", testPassword),
	}
	for kind := range repos {
		if _, err := tool.Open(kind); err != nil {
			t.Skipf("%s unavailable (run `make tools`): %v", kind, err)
		}
	}
	_, err := New(e.st, graph.New(e.st), e.box, tool.Lister, slog.New(slog.DiscardHandler)).Run(context.Background())
	if err == nil || strings.Contains(err.Error(), pw) {
		t.Errorf("run error: %v", err)
	}
	for kind, repo := range repos {
		got := e.status(t, repo).Error
		if !strings.Contains(got, secret.Redacted) || strings.Contains(got, pw) {
			t.Errorf("%s: error %q; want the address without its password", kind, got)
		}
	}
}

// restic alone would go on for 15 minutes.
func TestUnreachableServerIsReported(t *testing.T) {
	e := newStatusEnv(t)
	tool := tools.New(e.st, e.dir)
	if _, err := tool.Open("restic"); err != nil {
		t.Skipf("restic unavailable (run `make tools`): %v", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	repo := e.add(t, "restic", "rest:http://"+addr+"/x", testPassword)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, _ = New(e.st, graph.New(e.st), e.box, tool.Lister, slog.New(slog.DiscardHandler)).Run(ctx)
	if got := e.status(t, repo); got.OK || !strings.Contains(got.Error, "connection refused") {
		t.Errorf("status %+v; want connection refused", got)
	}
}

type listerFunc func(ctx context.Context) ([]backup.Snapshot, error)

func (f listerFunc) Snapshots(ctx context.Context, _ backup.Repo) ([]backup.Snapshot, error) {
	return f(ctx)
}

func (f listerFunc) Stats(context.Context, backup.Repo) (*backup.RepoStats, error) {
	return nil, errors.New("no stats")
}

// A run cut short marks the repository that used up its time, and leaves
// alone those it did not reach. A shutdown marks none.
func TestCutShortRun(t *testing.T) {
	hang := listerFunc(func(ctx context.Context) ([]backup.Snapshot, error) {
		<-ctx.Done()
		return nil, errors.New("signal: killed")
	})
	for _, timeout := range []bool{true, false} {
		e := newStatusEnv(t)
		first, second := e.add(t, "restic", "/a", "p"), e.add(t, "restic", "/b", "p")
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		if !timeout {
			cancel()
			ctx, cancel = context.WithCancel(context.Background())
			time.AfterFunc(50*time.Millisecond, cancel)
		}
		_, _ = NewWithLister(e.st, graph.New(e.st), e.box, slog.New(slog.DiscardHandler), hang).Run(ctx)
		cancel()
		if got := e.status(t, first); (got.Error == "The backup tool did not finish in time.") != timeout || (got.CheckedAt != "") != timeout {
			t.Errorf("timeout %v: first status %+v", timeout, got)
		}
		if got := e.status(t, second); got.CheckedAt != "" {
			t.Errorf("timeout %v: second status %+v; want none", timeout, got)
		}
	}
}
