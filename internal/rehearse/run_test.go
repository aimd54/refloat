// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunSetupErrorsExitTwo(t *testing.T) {
	cases := []struct {
		name    string
		opts    Options
		wantErr string
	}{
		{"invalid options", Options{}, "--project is required"},
		{"no repository", Options{Project: "lab"}, "no restic repository"},
		{"unknown kind", Options{Project: "lab", Kind: "tar"}, `--kind "tar"`},
		{"kopia needs --repo", Options{Project: "lab", Kind: "kopia", Env: []string{"KOPIA_PASSWORD=pw"}}, "no kopia repository: pass --repo"},
		{"no password", Options{Project: "lab", Repos: []string{"/srv/restic"}}, "no repository password"},
		{"no probes dir", Options{Project: "lab", Repos: []string{"/srv/restic"}, Env: []string{"RESTIC_PASSWORD=pw"},
			ProbesDir: "/nonexistent/probes"}, "--probes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			code, err := Run(context.Background(), c.opts, &out, slog.New(slog.DiscardHandler))
			if code != ExitSetup || err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("Run = %d, %v; want %d and an error containing %q", code, err, ExitSetup, c.wantErr)
			}
			if out.Len() != 0 {
				t.Errorf("text mode wrote to stdout on a setup error: %q", out.String())
			}
		})
	}
}

func TestRunSetupErrorJSON(t *testing.T) {
	var out bytes.Buffer
	code, err := Run(context.Background(), Options{Project: "lab", JSON: true}, &out, slog.New(slog.DiscardHandler))
	if code != ExitSetup || err == nil {
		t.Fatalf("Run = %d, %v; want %d and an error", code, err, ExitSetup)
	}
	var got struct {
		Project string `json:"project"`
		Verdict string `json:"verdict"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out.String())
	}
	if got.Project != "lab" || got.Verdict != "error" || !strings.Contains(got.Error, "no restic repository") {
		t.Errorf("JSON = %+v", got)
	}
}

func TestRunUnreachableSourceEngineExitsTwo(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	// restic never runs: observing the source engine fails first.
	t.Setenv("REFLOAT_RESTIC_BIN", "/bin/true")
	host := "unix://" + filepath.Join(t.TempDir(), "no-docker.sock")

	var out bytes.Buffer
	code, err := Run(context.Background(), Options{
		Project: "lab", Repos: []string{"/srv/restic"}, SourceHost: host,
		Env: []string{"RESTIC_PASSWORD=pw"},
	}, &out, slog.New(slog.DiscardHandler))
	if code != ExitSetup || err == nil || !strings.Contains(err.Error(), host) {
		t.Fatalf("Run = %d, %v; want %d and an error naming %s", code, err, ExitSetup, host)
	}
	if left, _ := filepath.Glob(filepath.Join(os.Getenv("TMPDIR"), "refloat-rehearse-*")); len(left) != 0 {
		t.Errorf("workspace left behind: %v", left)
	}
}
