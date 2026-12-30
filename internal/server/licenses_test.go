// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/version"
)

// TestLicensesNeedNoSignIn reads the texts without a session and looks
// for one phrase from each part.
func TestLicensesNeedNoSignIn(t *testing.T) {
	_, ts, client := newTestEnv(t)
	resp, err := client.Get(ts.URL + "/licenses.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("GET /licenses.txt = %d %q; want 200 text/plain", resp.StatusCode, ct)
	}
	for _, want := range []string{
		"additional permission under section 7",
		"GNU AFFERO GENERAL PUBLIC LICENSE",
		"Apache License 2.0",
		"elkjs 0.", "SIL OPEN FONT LICENSE",
		"modernc.org/sqlite", "The Go standard library",
		"github.com/restic/restic@v", "github.com/kopia/kopia@v",
		"The Borg Collective", "libreadline8 (Ubuntu 22.04)",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("/licenses.txt lacks %q", want)
		}
	}
}

// TestVersionLinksToTheSource checks the link offered to every visitor,
// and that a deployment can point it at its own source.
func TestVersionLinksToTheSource(t *testing.T) {
	srv, ts, client := newTestEnv(t)
	sourceURL := func() string {
		t.Helper()
		resp, err := client.Get(ts.URL + "/api/v1/version")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v struct {
			SourceURL string `json:"source_url"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v.SourceURL
	}
	if got := sourceURL(); got != version.SourceURL() || got == "" {
		t.Errorf("source_url = %q, want %q", got, version.SourceURL())
	}
	srv.cfg.SourceURL = "https://git.example/me/fork"
	if got := sourceURL(); got != srv.cfg.SourceURL {
		t.Errorf("source_url = %q, want the configured %q", got, srv.cfg.SourceURL)
	}
}
