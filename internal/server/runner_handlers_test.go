// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aimd54/refloat/internal/drill"
)

func TestCheckDrillRunner(t *testing.T) {
	var reached atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		switch {
		case r.URL.Path == "/_ping":
			w.Header().Set("Api-Version", "1.47")
		case strings.HasSuffix(r.URL.Path, "/version"):
			_, _ = io.WriteString(w, `{"Version":"28.3.2","Os":"linux","Arch":"arm64"}`)
		case r.Method == http.MethodPost:
			http.Error(w, "proxy-said-no", http.StatusForbidden)
		default:
			http.Error(w, "no such object", http.StatusNotFound)
		}
	}))
	defer proxy.Close()

	srv, ts, client := newTestEnv(t)
	if err := srv.st.PutSetting("drill.runners", map[string]any{"profiles": []map[string]string{
		{"name": "drill box/1", "docker_host": "tcp://user:hunter2-secret@" + strings.TrimPrefix(proxy.URL, "http://")},
	}}); err != nil {
		t.Fatal(err)
	}
	check := func(name string) (int, string) {
		t.Helper()
		resp, err := client.Post(ts.URL+"/api/v1/drill-runners/"+name+"/check", "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	const box = "drill%20box%2F1"

	if code, body := check(box); code != http.StatusUnauthorized || reached.Load() != 0 {
		t.Errorf("without a session: status %d, %d calls to the runner: %s", code, reached.Load(), body)
	}
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()

	code, body := check(box)
	var got drill.RunnerCheck
	if err := json.Unmarshal([]byte(body), &got); err != nil || code != http.StatusOK {
		t.Fatalf("status %d, %v: %s", code, err, body)
	}
	if got.State != "failed" || got.Reason != drill.ReasonRefused || len(got.Refused) != 1 || got.Refused[0] != "POST" || got.Engine == nil || got.Engine.Version != "28.3.2" {
		t.Errorf("got %s", body)
	}
	if strings.Contains(body, "hunter2") || strings.Contains(body, "proxy-said-no") {
		t.Errorf("the answer repeats a credential or the remote text: %s", body)
	}

	for _, name := range []string{"ghost", "tcp:%2F%2F127.0.0.1:1"} {
		if code, body := check(name); code != http.StatusNotFound || !strings.Contains(body, `"not_found"`) {
			t.Errorf("%s: status %d: %s", name, code, body)
		}
	}

	before := reached.Load()
	srv.EnableDemo("demo")
	if code, body := check(box); code != http.StatusForbidden || !strings.Contains(body, `"demo"`) || reached.Load() != before {
		t.Errorf("in the demo: status %d, %d calls to the runner: %s", code, reached.Load()-before, body)
	}
}
