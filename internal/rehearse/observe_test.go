// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/aimd54/refloat/internal/store"
)

func containerEntity(t *testing.T, id string, attrs map[string]any) store.Entity {
	t.Helper()
	raw, err := json.Marshal(attrs)
	if err != nil {
		t.Fatal(err)
	}
	return store.Entity{ID: id, Kind: "Container", NaturalKey: "e1/container/" + id, Attrs: raw}
}

func TestProjectMembers(t *testing.T) {
	containers := []store.Entity{
		containerEntity(t, "web", map[string]any{"name": "demo-web-1", "compose_project": "demo"}),
		containerEntity(t, "db", map[string]any{"name": "demo-db-1", "compose_project": "demo"}),
		containerEntity(t, "photos", map[string]any{"name": "immich-server-1", "compose_project": "immich"}),
		containerEntity(t, "proxy", map[string]any{"name": "caddy-1", "compose_project": "caddy"}),
		containerEntity(t, "loose", map[string]any{"name": "watchtower"}),
	}

	members, others := projectMembers(containers, "DEMO")
	if len(members) != 2 || members[0].ID != "web" || members[1].ID != "db" {
		t.Errorf("members = %+v; want web and db (case-insensitive match)", members)
	}
	if want := []string{"caddy", "immich"}; !slices.Equal(others, want) {
		t.Errorf("others = %v; want %v", others, want)
	}

	members, others = projectMembers(containers, "nextcloud")
	if len(members) != 0 {
		t.Errorf("members of an absent project = %+v", members)
	}
	if want := []string{"caddy", "demo", "immich"}; !slices.Equal(others, want) {
		t.Errorf("others = %v; want %v", others, want)
	}
}
