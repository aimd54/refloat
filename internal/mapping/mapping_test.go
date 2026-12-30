// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package mapping

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

type fixture struct {
	st     *store.Store
	g      *graph.Service
	m      *Mapper
	repoID string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := graph.New(st)
	f := &fixture{st: st, g: g, m: New(st, g, slog.New(slog.DiscardHandler))}

	ts := store.Now()
	mustNode := func(kind, nk string, attrs any) string {
		t.Helper()
		id, err := g.UpsertNode(ts, kind, nk, "docker:e1", attrs)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	// Compose project "immich": server + db containers.
	mustNode(graph.KindContainer, "e1/container/immich/server/1", map[string]any{
		"name": "immich-server-1", "compose_project": "immich", "compose_service": "server",
		"image": "ghcr.io/immich-app/immich-server:v1.99",
		"mounts": []map[string]any{
			{"type": "volume", "name": "immich_upload", "source": "immich_upload", "destination": "/usr/src/app/upload"},
		},
	})
	mustNode(graph.KindContainer, "e1/container/immich/db/1", map[string]any{
		"name": "immich-db-1", "compose_project": "immich", "compose_service": "db",
		"image": "postgres:16",
		"mounts": []map[string]any{
			{"type": "volume", "name": "immich_pgdata", "source": "immich_pgdata", "destination": "/var/lib/postgresql/data"},
		},
	})
	// Standalone container with a bind mount.
	mustNode(graph.KindContainer, "e1/container/vaultwarden", map[string]any{
		"name": "vaultwarden",
		"mounts": []map[string]any{
			{"type": "bind", "source": "/srv/vaultwarden/data", "destination": "/data"},
		},
	})

	repo, err := st.CreateBackupRepo("restic", "/backups/repo1", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.repoID = repo.ID

	f.addSnapshot(t, "s1", time.Now().Add(-time.Hour), []string{"/srv/immich/library"}, []string{"immich"})
	f.addSnapshot(t, "s2", time.Now().Add(-200*time.Hour), []string{"/srv/vaultwarden/data"}, nil)
	// Ambiguous: both service names appear as path segments.
	f.addSnapshot(t, "s3", time.Now().Add(-2*time.Hour), []string{"/srv/immich/vaultwarden-mirror/vaultwarden"}, nil)
	return f
}

func (f *fixture) addSnapshot(t *testing.T, id string, when time.Time, paths, tags []string) {
	t.Helper()
	_, err := f.g.UpsertNode(store.Now(), graph.KindBackupSnapshot,
		fmt.Sprintf("restic//backups/repo1@%s", id), "restic:"+f.repoID, map[string]any{
			"short_id": id, "time": when.UTC().Format(time.RFC3339),
			"paths": paths, "tags": tags,
		})
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) refresh(t *testing.T) {
	t.Helper()
	if err := f.m.Refresh(context.Background()); err != nil {
		t.Fatalf("refresh: %v", err)
	}
}

func TestServiceSynthesis(t *testing.T) {
	f := newFixture(t)
	f.refresh(t)

	services, err := f.st.ListServices()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]int{}
	for _, svc := range services {
		members, _ := f.st.ServiceMembers(svc.ID)
		names[svc.Name] = len(members)
	}
	if names["immich"] != 2 {
		t.Errorf("immich members = %d; want 2 (map: %v)", names["immich"], names)
	}
	if names["vaultwarden"] != 1 {
		t.Errorf("vaultwarden members = %d; want 1", names["vaultwarden"])
	}

	// User-set tier survives re-synthesis.
	svc, _ := f.st.ServiceByName("immich")
	if err := f.st.UpdateService(svc.ID, "Immich Photos", "gold", ""); err != nil {
		t.Fatal(err)
	}
	f.refresh(t)
	svc, _ = f.st.ServiceByName("immich")
	if svc.Tier != "gold" || svc.Origin != "user" {
		t.Errorf("user edits lost on re-synthesis: %+v", svc)
	}
}

func TestSuggestionsAndAutoConfirm(t *testing.T) {
	f := newFixture(t)
	f.refresh(t)

	immich, _ := f.st.ServiceByName("immich")
	vault, _ := f.st.ServiceByName("vaultwarden")

	// Tagged immich path → unambiguous → auto-confirmed as inferred.
	confirmed, err := f.st.ListMappings(store.MappingFilter{ServiceID: immich.ID, Statuses: []string{"confirmed"}})
	if err != nil {
		t.Fatal(err)
	}
	foundLibrary := false
	for _, m := range confirmed {
		subj, _ := ParseSubject(m.Subject)
		if subj.Path == "/srv/immich/library" {
			foundLibrary = true
			if m.Provenance != "inferred" {
				t.Errorf("auto-confirmed mapping provenance = %s; want inferred", m.Provenance)
			}
		}
	}
	if !foundLibrary {
		t.Error("immich library path was not auto-confirmed despite tag match")
	}

	// Exact bind path → auto-confirmed for vaultwarden.
	confirmed, _ = f.st.ListMappings(store.MappingFilter{ServiceID: vault.ID, Statuses: []string{"confirmed"}})
	if len(confirmed) == 0 {
		t.Error("vaultwarden bind-mount path was not auto-confirmed")
	}

	// Ambiguous path → suggested for both, confirmed for neither.
	suggested, _ := f.st.ListMappings(store.MappingFilter{Statuses: []string{"suggested"}})
	ambiguous := 0
	for _, m := range suggested {
		subj, _ := ParseSubject(m.Subject)
		if subj.Path == "/srv/immich/vaultwarden-mirror/vaultwarden" {
			ambiguous++
		}
	}
	if ambiguous != 2 {
		t.Errorf("ambiguous path suggestions = %d; want 2 (one per service)", ambiguous)
	}
}

func TestTriageDecisionsSurviveRefresh(t *testing.T) {
	f := newFixture(t)
	f.refresh(t)

	suggested, _ := f.st.ListMappings(store.MappingFilter{Statuses: []string{"suggested"}})
	if len(suggested) == 0 {
		t.Fatal("expected suggestions to triage")
	}
	target := suggested[0]
	if err := f.st.DecideMapping(target.ID, false); err != nil {
		t.Fatal(err)
	}

	f.refresh(t)

	m, err := f.st.MappingByID(target.ID)
	if err != nil || m == nil {
		t.Fatal(err)
	}
	if m.Status != "rejected" || m.Provenance != "asserted" {
		t.Errorf("decision overwritten by refresh: %+v", m)
	}
}

func TestRPOMeasurement(t *testing.T) {
	f := newFixture(t)
	f.refresh(t)

	now := time.Now()
	rpos, err := f.m.RPOForServices(now)
	if err != nil {
		t.Fatal(err)
	}

	immich, _ := f.st.ServiceByName("immich")
	vault, _ := f.st.ServiceByName("vaultwarden")

	ir := rpos[immich.ID]
	if !ir.Mapped {
		t.Fatal("immich should be mapped (auto-confirmed)")
	}
	if ir.MeasuredSeconds == nil {
		t.Fatal("immich RPO unmeasured")
	}
	if age := *ir.MeasuredSeconds; age < 3000 || age > 4200 {
		t.Errorf("immich RPO = %ds; want ≈ 1h", age)
	}
	if ir.Breach {
		t.Error("immich (1h old, silver 72h policy) should not breach")
	}

	vr := rpos[vault.ID]
	if !vr.Mapped || vr.MeasuredSeconds == nil {
		t.Fatal("vaultwarden should be mapped and measured")
	}
	if !vr.Breach {
		t.Error("vaultwarden (200h old, silver 72h policy) should breach")
	}

	// A service with no confirmed mapping reports honestly unknown.
	svc, _, err := f.st.EnsureServiceAuto("unmapped-thing")
	if err != nil {
		t.Fatal(err)
	}
	rpos, _ = f.m.RPOForServices(now)
	ur := rpos[svc.ID]
	if ur.Mapped || ur.MeasuredSeconds != nil {
		t.Errorf("unmapped service should report Mapped=false, got %+v", ur)
	}
}
