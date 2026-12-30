// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/aimd54/refloat/internal/store"
)

func getJSON(t *testing.T, c *http.Client, url string, out any) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d; want 200", url, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
}

type timelineResp struct {
	Cycles []struct {
		CycleTS string              `json:"cycle_ts"`
		Sources []string            `json:"sources"`
		Counts  map[string]int      `json:"counts"`
		Changes []store.GraphChange `json:"changes"`
	} `json:"cycles"`
	Total int `json:"total"`
}

func TestTimelineEndpoint(t *testing.T) {
	srv, ts, client := newTestEnv(t)

	// Authenticate (the timeline endpoint is protected).
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup",
		map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup = %d", resp.StatusCode)
	}

	seed := []store.GraphChange{
		{CycleTS: "2026-07-01T00:00:00.000000000Z", Source: "docker:e1", ObjectType: "entity", ChangeType: "appeared", Kind: "Container", Label: "app"},
		{CycleTS: "2026-07-01T00:00:00.000000000Z", Source: "docker:e1", ObjectType: "entity", ChangeType: "appeared", Kind: "Volume", Label: "data"},
		{CycleTS: "2026-07-02T00:00:00.000000000Z", Source: "docker:e1", ObjectType: "entity", ChangeType: "disappeared", Kind: "Volume", Label: "data"},
	}
	for _, c := range seed {
		if err := srv.st.InsertGraphChange(c); err != nil {
			t.Fatal(err)
		}
	}

	var out timelineResp
	getJSON(t, client, ts.URL+"/api/v1/timeline", &out)
	if out.Total != 3 {
		t.Fatalf("total = %d; want 3", out.Total)
	}
	if len(out.Cycles) != 2 {
		t.Fatalf("cycles = %d; want 2", len(out.Cycles))
	}
	// Newest cycle first, with its single disappearance.
	if out.Cycles[0].CycleTS != "2026-07-02T00:00:00.000000000Z" || out.Cycles[0].Counts["disappeared"] != 1 {
		t.Errorf("newest cycle = %+v", out.Cycles[0])
	}
	// The older cycle groups both appearances under one source.
	if out.Cycles[1].Counts["appeared"] != 2 || len(out.Cycles[1].Sources) != 1 {
		t.Errorf("older cycle = %+v", out.Cycles[1])
	}

	// Type filter narrows the result.
	var filtered timelineResp
	getJSON(t, client, ts.URL+"/api/v1/timeline?type=disappeared", &filtered)
	if filtered.Total != 1 || len(filtered.Cycles) != 1 {
		t.Errorf("type filter: total=%d cycles=%d; want 1/1", filtered.Total, len(filtered.Cycles))
	}

	// Protected without a session.
	noAuth := &http.Client{}
	resp2, err := noAuth.Get(ts.URL + "/api/v1/timeline")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("timeline without session = %d; want 401", resp2.StatusCode)
	}
}
