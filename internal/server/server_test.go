// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/config"
	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/notify"
	"github.com/aimd54/refloat/internal/runbook"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

func newTestEnv(t *testing.T) (*Server, *httptest.Server, *http.Client) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	box, _, err := secret.LoadOrCreate(filepath.Join(dir, "age.key"))
	if err != nil {
		t.Fatalf("box: %v", err)
	}

	log := slog.New(slog.NewTextHandler(testWriter{t}, nil))
	bus := NewBus()
	g := graph.New(st)
	engine := drill.NewEngine(st, g, box, bus, dir, log)
	mapper := mapping.New(st, g, log)
	scorer := score.New(st)
	rb := runbook.New(st, g, mapper, scorer, dir)
	nt := notify.New(st, box, mapper, scorer, bus, log)
	srv := New(config.Config{DataDir: dir}, st, box, g, collect.NewManager(st, bus, log), mapper, engine, scorer, rb, nt, bus, log)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	jar, _ := cookiejar.New(nil)
	return srv, ts, &http.Client{Jar: jar, Timeout: 5 * time.Second}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(string(bytes.TrimSpace(p)))
	return len(p), nil
}

func postJSON(t *testing.T, c *http.Client, url string, body any) *http.Response {
	t.Helper()
	raw, _ := json.Marshal(body)
	resp, err := c.Post(url, "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	return resp
}

func TestAuthFlow(t *testing.T) {
	_, ts, client := newTestEnv(t)

	// Fresh install: setup required.
	resp, err := client.Get(ts.URL + "/api/v1/auth/status")
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		SetupRequired bool `json:"setup_required"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&status)
	resp.Body.Close()
	if !status.SetupRequired {
		t.Fatal("fresh install should require setup")
	}

	// Protected endpoint without a session.
	resp, _ = client.Get(ts.URL + "/api/v1/auth/me")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me without session = %d; want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// Weak password rejected.
	resp = postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "short"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("weak setup = %d; want 400", resp.StatusCode)
	}
	resp.Body.Close()

	// Setup creates the account and logs in.
	resp = postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "a-long-password"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup = %d; want 201", resp.StatusCode)
	}
	resp.Body.Close()

	// Setup is one-shot.
	resp = postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "again", "password": "another-long-one"})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second setup = %d; want 409", resp.StatusCode)
	}
	resp.Body.Close()

	// Session from setup works.
	resp, _ = client.Get(ts.URL + "/api/v1/auth/me")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("me = %d; want 200", resp.StatusCode)
	}
	var me struct {
		Username string `json:"username"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	if me.Username != "admin" {
		t.Fatalf("me.username = %q", me.Username)
	}

	// Logout kills the session.
	resp = postJSON(t, client, ts.URL+"/api/v1/auth/logout", nil)
	resp.Body.Close()
	resp, _ = client.Get(ts.URL + "/api/v1/auth/me")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me after logout = %d; want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// Wrong password.
	resp = postJSON(t, client, ts.URL+"/api/v1/auth/login", map[string]string{"username": "admin", "password": "not-the-password"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad login = %d; want 401", resp.StatusCode)
	}
	resp.Body.Close()

	// Correct login.
	resp = postJSON(t, client, ts.URL+"/api/v1/auth/login", map[string]string{"username": "admin", "password": "a-long-password"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d; want 200", resp.StatusCode)
	}
	resp.Body.Close()
	resp, _ = client.Get(ts.URL + "/api/v1/auth/me")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("me after login = %d; want 200", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestSecurityHeaders(t *testing.T) {
	_, ts, client := newTestEnv(t)
	resp, err := client.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if got := resp.Header.Get("Content-Security-Policy"); got == "" {
		t.Error("missing Content-Security-Policy")
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q", got)
	}
}

func TestProtectedEndpointsRequireAuth(t *testing.T) {
	_, ts, client := newTestEnv(t)
	for _, path := range []string{"/api/v1/events", "/api/v1/auth/me"} {
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s = %d; want 401", path, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

func TestOpenAPIServed(t *testing.T) {
	_, ts, client := newTestEnv(t)
	resp, err := client.Get(ts.URL + "/api/v1/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("openapi = %d; want 200", resp.StatusCode)
	}
}

func TestSPAServed(t *testing.T) {
	_, ts, client := newTestEnv(t)

	// Root and deep links serve the app shell without auth.
	for _, path := range []string{"/", "/services/abc123", "/runbook"} {
		resp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d; want 200", path, resp.StatusCode)
		}
		if !bytes.Contains(body, []byte("<div id=\"app\">")) {
			t.Errorf("GET %s did not serve the SPA shell", path)
		}
	}

	// API 404s must not fall through to the SPA.
	resp, err := client.Get(ts.URL + "/api/v1/does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/html") {
		t.Errorf("unknown API path served HTML (Content-Type %q)", ct)
	}
}
