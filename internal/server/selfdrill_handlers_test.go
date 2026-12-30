// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/aimd54/refloat/internal/store"
)

func TestSelfDrill(t *testing.T) {
	srv, ts, client := newTestEnv(t)
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup",
		map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()

	// Starts unconfigured but reports where its data lives.
	var st selfDrillStatus
	getJSON(t, client, ts.URL+"/api/v1/self-drill", &st)
	if st.Configured {
		t.Fatal("self-drill should start unconfigured")
	}
	if st.DataDir == "" {
		t.Error("data_dir should be reported so the UI can suggest a path")
	}

	repo, err := srv.st.CreateBackupRepo("restic", "/backups/self", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Setup wires the service, mapping, and canned L1/L2 drills.
	resp = postJSON(t, client, ts.URL+"/api/v1/self-drill",
		map[string]string{"repo_id": repo.ID, "path": "/data"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("setup = %d; want 200", resp.StatusCode)
	}
	var out selfDrillStatus
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.Configured || out.RepoID != repo.ID || out.Path != "/data" {
		t.Fatalf("status after setup = %+v", out)
	}
	if len(out.Drills) != 2 {
		t.Fatalf("self drills = %d; want L1 and L2", len(out.Drills))
	}

	svc, err := srv.st.ServiceByName(selfServiceName)
	if err != nil || svc == nil {
		t.Fatalf("self service missing: %v", err)
	}
	if svc.Tier != "gold" || svc.Origin != "user" {
		t.Errorf("self service tier/origin = %s/%s; want gold/user", svc.Tier, svc.Origin)
	}
	maps, err := srv.st.ListMappings(store.MappingFilter{ServiceID: svc.ID, Statuses: []string{"confirmed"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(maps) != 1 {
		t.Errorf("confirmed mappings = %d; want 1", len(maps))
	}

	// Idempotent: a second setup updates in place, never duplicates.
	resp2 := postJSON(t, client, ts.URL+"/api/v1/self-drill",
		map[string]string{"repo_id": repo.ID, "path": "/data"})
	resp2.Body.Close()
	drills, _ := srv.st.ListDrills()
	selfDrills := 0
	for _, d := range drills {
		if d.ServiceID == svc.ID {
			selfDrills++
		}
	}
	if selfDrills != 2 {
		t.Errorf("after re-setup, self drills = %d; want 2", selfDrills)
	}

	// An unknown repo is rejected.
	bad := postJSON(t, client, ts.URL+"/api/v1/self-drill",
		map[string]string{"repo_id": "does-not-exist", "path": "/data"})
	if bad.StatusCode != http.StatusNotFound {
		t.Errorf("unknown repo = %d; want 404", bad.StatusCode)
	}
	bad.Body.Close()

	// Protected.
	noAuth := &http.Client{}
	r, err := noAuth.Get(ts.URL + "/api/v1/self-drill")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusUnauthorized {
		t.Errorf("self-drill without session = %d; want 401", r.StatusCode)
	}
}
