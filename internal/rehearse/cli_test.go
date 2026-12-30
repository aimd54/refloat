// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	opts, err := ParseArgs([]string{
		"--project", "immich",
		"--kind", "borg",
		"--repo", "/srv/borg", "--repo", "ssh://backup.example/./immich",
		"--password-file", "/root/.borg-pw",
		"--path", "/srv/dumps",
		"--needs", "edge/caddy", "--needs", "reverse-proxy",
		"--source-host", "unix:///var/run/docker.sock",
		"--drill-host", "tcp://newbox.example:2375",
		"--probes", "/etc/refloat/probes",
		"--max-wall-clock", "90m",
		"--max-scratch-gb", "500",
		"--keep", "--json",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("ParseArgs: %v (stderr %q)", err, stderr.String())
	}
	want := Options{
		Project:      "immich",
		Kind:         "borg",
		Repos:        []string{"/srv/borg", "ssh://backup.example/./immich"},
		PasswordFile: "/root/.borg-pw",
		Paths:        []string{"/srv/dumps"},
		Needs:        []string{"edge/caddy", "reverse-proxy"},
		SourceHost:   "unix:///var/run/docker.sock",
		DrillHost:    "tcp://newbox.example:2375",
		ProbesDir:    "/etc/refloat/probes",
		MaxWallClock: 90 * time.Minute,
		MaxScratchGB: 500,
		Keep:         true,
		JSON:         true,
	}
	if opts.Project != want.Project || opts.Kind != want.Kind || !slices.Equal(opts.Repos, want.Repos) || opts.PasswordFile != want.PasswordFile ||
		!slices.Equal(opts.Paths, want.Paths) || !slices.Equal(opts.Needs, want.Needs) || opts.SourceHost != want.SourceHost || opts.DrillHost != want.DrillHost || opts.ProbesDir != want.ProbesDir ||
		opts.MaxWallClock != want.MaxWallClock || opts.MaxScratchGB != want.MaxScratchGB || opts.Keep != want.Keep || opts.JSON != want.JSON {
		t.Errorf("opts = %+v\nwant   %+v", opts, want)
	}
	if opts, err := ParseArgs([]string{"--project", "x"}, &stdout, &stderr); err != nil || opts.Kind != "restic" {
		t.Errorf("default kind = %q, %v; want restic", opts.Kind, err)
	}
	if stdout.Len()+stderr.Len() != 0 {
		t.Errorf("a valid parse printed: %q %q", stdout.String(), stderr.String())
	}
}

func TestParseArgsHelpGoesToStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	_, err := ParseArgs([]string{"--help"}, &stdout, &stderr)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("err = %v; want flag.ErrHelp", err)
	}
	for _, want := range []string{"Usage: refloat rehearse --project NAME", "-drill-host", "-kind", "RESTIC_PASSWORD_FILE", "BORG_PASSPHRASE", "KOPIA_PASSWORD", "Exit status: 0"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("help is missing %q:\n%s", want, stdout.String())
		}
	}
	if stderr.Len() != 0 {
		t.Errorf("help wrote to stderr: %q", stderr.String())
	}
}

func TestMainExitCodes(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantCode   int
		wantStderr string
	}{
		{"help", []string{"-h"}, ExitPassed, ""},
		{"missing project", nil, ExitSetup, "--project is required"},
		{"unknown flag", []string{"--bogus"}, ExitSetup, "flag provided but not defined: -bogus"},
		{"positional argument", []string{"immich"}, ExitSetup, `unexpected argument "immich" (did you mean --project immich?)`},
		{"ssh host", []string{"--project", "x", "--drill-host", "ssh://me@box"}, ExitSetup, "ssh:// is not supported"},
		{"unknown kind", []string{"--project", "x", "--kind", "tar"}, ExitSetup, `--kind "tar": want restic, borg or kopia`},
		{"empty needs", []string{"--project", "x", "--needs", ""}, ExitSetup, "--needs must not be empty"},
		{"no password", []string{"--project", "x", "--repo", "/srv/restic"}, ExitSetup, "refloat rehearse: no repository password"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Main(context.Background(), c.args, nil, &stdout, &stderr)
			if code != c.wantCode {
				t.Errorf("exit = %d; want %d (stderr %q)", code, c.wantCode, stderr.String())
			}
			if !strings.Contains(stderr.String(), c.wantStderr) {
				t.Errorf("stderr = %q; want it to contain %q", stderr.String(), c.wantStderr)
			}
		})
	}
}
