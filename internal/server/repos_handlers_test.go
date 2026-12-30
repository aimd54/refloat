// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/collect/resticcol"
	"github.com/aimd54/refloat/internal/restic"
	"github.com/aimd54/refloat/internal/store"
)

func TestCreateRepoKinds(t *testing.T) {
	_, ts, client := newTestEnv(t)
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()

	cases := []struct {
		name string
		body map[string]string
		want int
	}{
		{"restic by default", map[string]string{"uri": "/backups/restic", "password": "p"}, http.StatusCreated},
		{"borg", map[string]string{"kind": "borg", "uri": "/backups/borg", "password": "p"}, http.StatusCreated},
		{"unencrypted borg", map[string]string{"kind": "borg", "uri": "/backups/borg-plain"}, http.StatusCreated},
		{"kopia on s3", map[string]string{"kind": "kopia", "uri": "s3:s3.example.com/lab/kopia", "password": "p"}, http.StatusCreated},
		{"kopia with an unknown storage", map[string]string{"kind": "kopia", "uri": "sftp:host:/x", "password": "p"}, http.StatusBadRequest},
		{"restic without a password", map[string]string{"uri": "/backups/r2"}, http.StatusBadRequest},
		{"unknown kind", map[string]string{"kind": "duplicati", "uri": "/x", "password": "p"}, http.StatusBadRequest},
	}
	for _, c := range cases {
		resp := postJSON(t, client, ts.URL+"/api/v1/repos", c.body)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d; want %d", c.name, resp.StatusCode, c.want)
		}
	}
}

func getRepos(t *testing.T, client *http.Client, base string) []repoResponse {
	t.Helper()
	resp, err := client.Get(base + "/api/v1/repos")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out []repoResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("list repos: status %d, %v", resp.StatusCode, err)
	}
	return out
}

// waitRepo polls the one repository until no read is awaited.
func waitRepo(t *testing.T, client *http.Client, base string) repoStatus {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if s := getRepos(t, client, base)[0].Status; s.State != "pending" {
			return s
		}
	}
	t.Fatal("the repository stayed pending")
	return repoStatus{}
}

func TestDuplicateRepo(t *testing.T) {
	_, ts, client := newTestEnv(t)
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()

	for i, uri := range []string{"/backups/restic", "/backups/restic", "  /backups/restic\n"} {
		resp := postJSON(t, client, ts.URL+"/api/v1/repos", map[string]string{"uri": uri, "password": "p"})
		var e apiError
		_ = json.NewDecoder(resp.Body).Decode(&e)
		resp.Body.Close()
		if i == 0 {
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("first add: status %d", resp.StatusCode)
			}
			continue
		}
		if resp.StatusCode != http.StatusConflict || e.Error.Code != "repo_exists" || !strings.Contains(e.Error.Message, "already in the list") {
			t.Errorf("adding %q again: status %d, %+v", uri, resp.StatusCode, e.Error)
		}
	}
	if repos := getRepos(t, client, ts.URL); len(repos) != 1 {
		t.Errorf("%d repositories; want 1", len(repos))
	}
}

func TestRepoStatusFlow(t *testing.T) {
	bin, err := restic.ResolveBinary("")
	if err != nil {
		t.Skipf("restic binary unavailable (run `make tools`): %v", err)
	}
	srv, ts, client := newTestEnv(t)
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	srv.collect.Register(resticcol.New(srv.st, srv.graph, srv.box, tools.New(srv.st, dir).Lister, log))

	uri := filepath.Join(dir, "repo")
	resp, err := client.Post(ts.URL+"/api/v1/collect/restic", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a scan without a session: status %d; want 401", resp.StatusCode)
	}
	resp = postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()

	resp = postJSON(t, client, ts.URL+"/api/v1/repos", map[string]string{"uri": uri, "password": "p4ssw0rd"})
	var created repoResponse
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if created.Status.State != "pending" {
		t.Errorf("after adding: %+v; want pending", created.Status)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.collect.Start(ctx); close(done) }()
	stop := func() { cancel(); <-done }
	defer stop()

	if s := waitRepo(t, client, ts.URL); s.State != "failed" || !strings.Contains(s.Error, "repository does not exist") || s.CheckedAt == "" {
		t.Errorf("missing repository: %+v", s)
	}

	cmd := exec.Command(bin, "init")
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+uri, "RESTIC_PASSWORD=p4ssw0rd", "RESTIC_CACHE_DIR="+filepath.Join(dir, "cache"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restic init: %v\n%s", err, out)
	}
	resp = postJSON(t, client, ts.URL+"/api/v1/collect/restic", nil)
	resp.Body.Close()
	if s := getRepos(t, client, ts.URL)[0].Status; s.State != "pending" {
		t.Errorf("after trying again: %+v; want pending", s)
	}
	if s := waitRepo(t, client, ts.URL); s.State != "ok" || s.Snapshots == nil || *s.Snapshots != 0 || s.Error != "" {
		t.Errorf("empty repository: %+v; want ok with 0 snapshots", s)
	}

	// A manager that has run nothing, as after a restart.
	stop()
	srv.collect = collect.NewManager(srv.st, srv.bus, log)
	if s := getRepos(t, client, ts.URL)[0].Status; s.State != "ok" {
		t.Errorf("after a restart: %+v; want ok", s)
	}

	if err := srv.st.DeleteBackupRepo(created.ID); err != nil {
		t.Fatal(err)
	}
	if err := srv.st.PutRepoStatus(created.ID, store.RepoStatus{OK: true, CheckedAt: store.Now()}); err != nil {
		t.Fatal(err)
	}
	if s, err := srv.st.RepoStatus(created.ID); err != nil || s.CheckedAt != "" {
		t.Errorf("status of a removed repository: %+v, %v; want none", s, err)
	}
}

func TestScanOfDisabledCollector(t *testing.T) {
	srv, ts, client := newTestEnv(t)
	srv.collect.Register(resticcol.New(srv.st, srv.graph, srv.box, nil, slog.New(slog.DiscardHandler)))
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()
	if err := srv.st.PutSetting("collector.restic", map[string]bool{"enabled": false}); err != nil {
		t.Fatal(err)
	}
	resp = postJSON(t, client, ts.URL+"/api/v1/repos", map[string]string{"uri": "/backups/restic", "password": "p"})
	resp.Body.Close()
	if s := getRepos(t, client, ts.URL)[0].Status; s.State != "unchecked" {
		t.Errorf("status %+v; want unchecked", s)
	}
	resp = postJSON(t, client, ts.URL+"/api/v1/collect/restic", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("scan: status %d; want 409", resp.StatusCode)
	}
}
