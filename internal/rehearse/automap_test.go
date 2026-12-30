// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

func TestPlanMappings(t *testing.T) {
	members := []store.Entity{
		containerEntity(t, "web", map[string]any{"name": "lab-web-1", "compose_service": "web",
			"mounts": []map[string]any{
				{"type": "bind", "source": "/srv/lab/html", "destination": "/usr/share/nginx/html"},
				{"type": "tmpfs", "source": "", "destination": "/run"},
			}}),
		containerEntity(t, "db", map[string]any{"name": "lab-db-1", "compose_service": "db",
			"mounts": []map[string]any{
				{"type": "volume", "name": "pg", "source": "/var/lib/docker/volumes/pg/_data", "destination": "/var/lib/postgresql/data"},
				{"type": "bind", "source": "/srv/lab/dumps", "destination": "/dumps"},
			}}),
		containerEntity(t, "media", map[string]any{"name": "media",
			"mounts": []map[string]any{
				{"type": "bind", "source": "/srv/media", "destination": "/media"},
			}}),
	}
	candidates := []mapping.Subject{
		{RepoID: "r1", Path: "/srv/lab"},
		{RepoID: "r1", Path: "/srv/media/library"},
		{RepoID: "r2", Path: "/srv/exports/pg"},
	}

	coverage, confirm, err := planMappings(members, candidates, []string{"/srv/exports/pg", "/srv/lab/html"})
	if err != nil {
		t.Fatal(err)
	}
	wantCoverage := []MountCoverage{
		{Container: "db", Dest: "/dumps", Source: "/srv/lab/dumps", Covered: true, Path: "/srv/lab/dumps"},
		{Container: "db", Dest: "/var/lib/postgresql/data", Source: "/var/lib/docker/volumes/pg/_data"},
		{Container: "media", Dest: "/media", Source: "/srv/media", Covered: true, Path: "/srv/media/library"},
		{Container: "web", Dest: "/usr/share/nginx/html", Source: "/srv/lab/html", Covered: true, Path: "/srv/lab/html"},
	}
	if len(coverage) != len(wantCoverage) {
		t.Fatalf("coverage = %+v; want %+v", coverage, wantCoverage)
	}
	for i := range wantCoverage {
		if coverage[i] != wantCoverage[i] {
			t.Errorf("coverage[%d] = %+v; want %+v", i, coverage[i], wantCoverage[i])
		}
	}
	// Each confirmed subject is narrowed to what L4 restores, once.
	wantConfirm := map[mapping.Subject]bool{
		{RepoID: "r1", Path: "/srv/lab/html"}:      true,
		{RepoID: "r1", Path: "/srv/lab/dumps"}:     true,
		{RepoID: "r1", Path: "/srv/media/library"}: true,
		{RepoID: "r2", Path: "/srv/exports/pg"}:    true,
	}
	if len(confirm) != len(wantConfirm) {
		t.Fatalf("confirm = %+v; want %d subjects", confirm, len(wantConfirm))
	}
	for _, s := range confirm {
		if !wantConfirm[s] {
			t.Errorf("unexpected confirmed subject %+v", s)
		}
	}

	if _, _, err := planMappings(members, candidates, []string{"/srv/nowhere"}); err == nil ||
		!strings.Contains(err.Error(), "--path /srv/nowhere: no snapshot") {
		t.Errorf("unknown --path: err = %v", err)
	}
}

func TestAutoMapConfirmsWhatL4Uses(t *testing.T) {
	ws := testWorkspace(t)
	repo, err := ws.st.CreateBackupRepo("restic", "/backups/repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := store.Now()
	if _, err := ws.g.UpsertNode(ts, graph.KindBackupSnapshot, "restic//backups/repo@aaaa1111", "restic:"+repo.ID,
		map[string]any{"short_id": "aaaa1111", "time": "2026-09-30T03:00:00Z", "paths": []string{"/srv/lab"}}); err != nil {
		t.Fatal(err)
	}
	webID, err := ws.g.UpsertNode(ts, graph.KindContainer, "e1/container/lab/web/1", "docker:e1", map[string]any{
		"name": "lab-web-1", "compose_project": "lab", "compose_service": "web",
		"mounts": []map[string]any{{"type": "bind", "source": "/srv/lab/html", "destination": "/usr/share/nginx/html"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, _, err := ws.st.EnsureServiceAuto("lab")
	if err != nil {
		t.Fatal(err)
	}
	web, err := ws.g.NodeByID(webID)
	if err != nil || web == nil {
		t.Fatalf("web node: %v", err)
	}

	coverage, err := autoMap(ws, svc, []store.Entity{*web}, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if len(coverage) != 1 || !coverage[0].Covered {
		t.Fatalf("coverage = %+v", coverage)
	}
	rows, err := ws.st.ListMappings(store.MappingFilter{ServiceID: svc.ID, Statuses: []string{"confirmed"}})
	if err != nil || len(rows) != 1 {
		t.Fatalf("confirmed mappings = %+v, %v; want 1", rows, err)
	}
	want := mapping.Subject{RepoID: repo.ID, Path: "/srv/lab/html"}.String()
	if rows[0].Subject != want || rows[0].Provenance != "asserted" {
		t.Errorf("mapping = %s (%s); want %s (asserted)", rows[0].Subject, rows[0].Provenance, want)
	}
}
