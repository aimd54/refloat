// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	ok := Options{Project: "immich"}
	cases := []struct {
		name    string
		mutate  func(*Options)
		wantErr string // "" = valid
	}{
		{"minimal", func(*Options) {}, ""},
		{"everything", func(o *Options) {
			o.Kind = "borg"
			o.Repos = []string{"/srv/borg", "ssh://backup.example/./borg"}
			o.Paths = []string{"/srv/dumps"}
			o.SourceHost = "unix:///var/run/docker.sock"
			o.DrillHost = "tcp://newbox.example:2375"
			o.ProbesDir = "./probes"
			o.MaxWallClock = 90 * time.Minute
			o.MaxScratchGB = 200
		}, ""},
		{"no project", func(o *Options) { o.Project = "  " }, "--project is required"},
		{"unknown kind", func(o *Options) { o.Kind = "duplicity" }, `--kind "duplicity": want restic, borg or kopia`},
		{"empty repo", func(o *Options) { o.Repos = []string{""} }, "--repo must not be empty"},
		{"relative path", func(o *Options) { o.Paths = []string{"dumps"} }, "must be an absolute path"},
		{"ssh drill host", func(o *Options) { o.DrillHost = "ssh://me@newbox" }, "ssh:// is not supported"},
		{"bare source host", func(o *Options) { o.SourceHost = "newbox:2375" }, "want unix:///path/to/docker.sock or tcp://host:port"},
		{"ssh DOCKER_HOST", func(o *Options) { o.Env = []string{"DOCKER_HOST=ssh://me@box"} }, "DOCKER_HOST ssh://me@box: ssh:// is not supported"},
		{"password in a host", func(o *Options) { o.DrillHost = "http://bob:hun/ter2@h:1" }, `--drill-host "http://[REDACTED]": want`},
		{"password in an ssh host", func(o *Options) { o.DrillHost = "ssh://bob:hun/ter2@h" }, "--drill-host ssh://[REDACTED]: ssh://"},
		{"DOCKER_HOST unused", func(o *Options) {
			o.SourceHost, o.DrillHost = "unix:///var/run/docker.sock", "tcp://newbox.example:2375"
			o.Env = []string{"DOCKER_HOST=ssh://me@box"}
		}, ""},
		{"negative wall clock", func(o *Options) { o.MaxWallClock = -time.Minute }, "--max-wall-clock must not be negative"},
		{"negative scratch", func(o *Options) { o.MaxScratchGB = -1 }, "--max-scratch-gb must not be negative"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := ok
			c.mutate(&o)
			err := o.Validate()
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("Validate() = %v; want nil", err)
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("Validate() = %v; want an error containing %q", err, c.wantErr)
			}
		})
	}
}

func TestRepoURIs(t *testing.T) {
	env := []string{"RESTIC_REPOSITORY=/env-restic", "BORG_REPO=/env-borg"}
	cases := []struct {
		name, kind string
		repos      []string
		env        []string
		want       string
		wantErr    string
	}{
		{"flags win", "", []string{"/a", "/b"}, env, "/a,/b", ""},
		{"restic env", "", nil, env, "/env-restic", ""},
		{"borg env", "borg", nil, env, "/env-borg", ""},
		{"kopia has no env", "kopia", nil, env, "", "no kopia repository: pass --repo"},
		{"none", "", nil, nil, "", "no restic repository"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := repoURIs(Options{Kind: c.kind, Repos: c.repos, Env: c.env})
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v; want it to contain %q", err, c.wantErr)
				}
				return
			}
			if err != nil || strings.Join(got, ",") != c.want {
				t.Fatalf("repoURIs = %v, %v; want %s", got, err, c.want)
			}
		})
	}
}

func TestRepoPassword(t *testing.T) {
	dir := t.TempDir()
	flagFile := filepath.Join(dir, "flag-pw")
	envFile := filepath.Join(dir, "env-pw")
	emptyFile := filepath.Join(dir, "empty")
	for name, content := range map[string]string{flagFile: "from-flag-file\n", envFile: "  from-env-file  \n", emptyFile: "\n"} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	both := []string{"RESTIC_PASSWORD_FILE=" + envFile, "RESTIC_PASSWORD=from-env"}
	all := append([]string{"BORG_PASSPHRASE=from-borg", "KOPIA_PASSWORD=from-kopia"}, both...)
	cases := []struct {
		name    string
		opts    Options
		want    string
		wantErr string
	}{
		{"flag file wins", Options{PasswordFile: flagFile, Env: both}, "from-flag-file", ""},
		{"env file next, trimmed", Options{Env: both}, "from-env-file", ""},
		{"env password last", Options{Env: []string{"RESTIC_PASSWORD=from-env"}}, "from-env", ""},
		{"borg reads BORG_PASSPHRASE", Options{Kind: "borg", Env: all}, "from-borg", ""},
		{"borg ignores restic variables", Options{Kind: "borg", Env: both}, "", "set BORG_PASSPHRASE"},
		{"kopia reads KOPIA_PASSWORD", Options{Kind: "kopia", Env: all}, "from-kopia", ""},
		{"kopia: flag file wins", Options{Kind: "kopia", PasswordFile: flagFile, Env: all}, "from-flag-file", ""},
		{"nothing", Options{}, "", "no repository password"},
		{"empty file", Options{PasswordFile: emptyFile}, "", "is empty"},
		{"missing file", Options{PasswordFile: filepath.Join(dir, "nope")}, "", "read the repository password"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := repoPassword(c.opts)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v; want it to contain %q", err, c.wantErr)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("repoPassword = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}
