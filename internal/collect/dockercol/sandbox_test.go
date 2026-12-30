// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

const (
	sandboxAnon = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	lateAnon    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	appAnon     = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
)

// inventorySnapshot is the Immich stack beside containers of its owner
// whose names or labels resemble a drill's.
func inventorySnapshot() *Snapshot {
	s := fixtureSnapshot(true)
	s.Containers = append(s.Containers,
		ContainerInfo{ID: "u1", Name: "rf-drill-notes", Image: "demo/notes:1", State: "running",
			Mounts: []MountInfo{{Type: "volume", Name: appAnon, Destination: "/data", RW: true}}},
		ContainerInfo{ID: "u2", Name: "bench", Image: "demo/bench:1", State: "running",
			Labels: map[string]string{DrillLabel: "false"}},
	)
	s.Volumes = append(s.Volumes, VolumeInfo{Name: appAnon, Driver: "local", Labels: map[string]string{"com.docker.volume.anonymous": ""}})
	return s
}

// withSandbox adds an L4 sandbox of the stack. Its server runs an image
// built by compose, whose labels a container inherits.
func withSandbox(s *Snapshot) *Snapshot {
	const base = "rf-drill-l4-0123abcd"
	labels := func(extra ...string) map[string]string {
		m := map[string]string{DrillLabel: "true", "app.refloat.io/created": "2026-12-30T10:00:00Z"}
		for i := 0; i < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}
	nets := func(aliases ...string) []ContainerNetwork {
		return []ContainerNetwork{{Name: base + "-net", Aliases: aliases}}
	}
	data := MountInfo{Type: "volume", Name: base + "-v0", Destination: "/data", RW: true}
	s.Containers = append(s.Containers,
		ContainerInfo{ID: "s1", Name: base + "-util", Image: "busybox", State: "running", Labels: labels(), Networks: nets(), Mounts: []MountInfo{data}},
		ContainerInfo{ID: "s2", Name: base + "-database", Image: "postgres:16", State: "running", Labels: labels(), Networks: nets("database"),
			Mounts: []MountInfo{{Type: "volume", Name: sandboxAnon, Destination: "/var/lib/postgresql/data", RW: true}}},
		ContainerInfo{ID: "s3", Name: base + "-immich-server", Image: "immich-local", State: "running",
			Labels:         labels("com.docker.compose.project", "immich", "com.docker.compose.service", "immich-server"),
			ComposeProject: "immich", ComposeService: "immich-server",
			Env: []EnvVar{{Name: "REDIS_HOSTNAME", Value: "redis"}}, Networks: nets("immich-server"), Mounts: []MountInfo{data}},
	)
	s.Volumes = append(s.Volumes,
		VolumeInfo{Name: base + "-v0", Driver: "local", Labels: labels()},
		VolumeInfo{Name: sandboxAnon, Driver: "local", Labels: map[string]string{"com.docker.volume.anonymous": ""}},
		VolumeInfo{Name: lateAnon, Driver: "local", Labels: map[string]string{"com.docker.volume.anonymous": ""}},
	)
	s.sandboxVolumes = []string{lateAnon}
	s.Networks = append(s.Networks, NetworkInfo{ID: "n2", Name: base + "-net", Driver: "bridge", Internal: true, Labels: labels()})
	return s
}

func TestSandboxStaysOutOfInventory(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.DiscardHandler)
	g := graph.New(st)
	m := mapping.New(st, g, log)

	// observe runs one cycle and returns the graph hash, the live natural
	// keys, the services and the timeline length.
	observe := func(snap *Snapshot) (hash string, keys, services []string, changes int) {
		t.Helper()
		if _, err := NewWithClient(st, g, log, &fakeClient{build: func() *Snapshot { return snap }}).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := m.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		hash, _, _, err := g.ComputeHash()
		if err != nil {
			t.Fatal(err)
		}
		ents, err := st.ListEntities(store.EntityFilter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			keys = append(keys, e.NaturalKey)
		}
		svcs, err := st.ListServices()
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range svcs {
			services = append(services, s.Name)
		}
		all, err := st.ListGraphChanges(store.ChangeFilter{})
		if err != nil {
			t.Fatal(err)
		}
		return hash, keys, services, len(all)
	}

	hash, keys, services, changes := observe(inventorySnapshot())
	if want := []string{"bench", "immich", "rf-drill-notes"}; !slices.Equal(services, want) {
		t.Fatalf("services before the drill = %v; want %v", services, want)
	}
	for _, want := range []string{"engine-1/container/immich/immich-server/1", "engine-1/container/rf-drill-notes", "engine-1/volume/" + appAnon} {
		if !slices.Contains(keys, want) {
			t.Errorf("%s is missing before the drill", want)
		}
	}
	for _, step := range []struct {
		name string
		snap *Snapshot
	}{{"during", withSandbox(inventorySnapshot())}, {"after", inventorySnapshot()}} {
		h, k, s, c := observe(step.snap)
		if !slices.Equal(k, keys) {
			t.Errorf("%s the drill: entities\n%s\nwant\n%s", step.name, strings.Join(k, "\n"), strings.Join(keys, "\n"))
		}
		if !slices.Equal(s, services) {
			t.Errorf("%s the drill: services = %v; want %v", step.name, s, services)
		}
		if h != hash {
			t.Errorf("%s the drill: the graph hash changed", step.name)
		}
		if c != changes {
			t.Errorf("%s the drill: timeline has %d rows; want %d", step.name, c, changes)
		}
	}

	metas, err := st.Observations("docker", "engine-1", 2)
	if err != nil || len(metas) != 2 {
		t.Fatalf("observations: %v %v", metas, err)
	}
	for _, meta := range metas {
		raw, err := st.ObservationPayload(meta.ID)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := collect.Decompress(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(payload), "immich-server-1") || strings.Contains(string(payload), "rf-drill-l4") {
			t.Errorf("observation %d does not hold the app alone", meta.ID)
		}
	}
}

// TestSnapshotNotesLateSandboxVolumes starts a drill between the list of
// containers and the list of volumes, with one volume whose container is
// listed by the end and one whose container is not.
func TestSnapshotNotesLateSandboxVolumes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Api-Version", "1.47")
		var body any = []any{}
		switch _, route, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); {
		case r.URL.Path == "/_ping":
			return
		case route == "info":
			body = map[string]any{"ID": "engine-1", "SystemTime": "2026-12-30T10:00:00.5Z"}
		case route == "containers/json" && strings.Contains(r.URL.Query().Get("filters"), DrillLabel+"=true"):
			body = []any{map[string]any{"Id": "s2", "Mounts": []any{map[string]any{"Type": "volume", "Name": lateAnon}}}}
		case route == "volumes":
			body = map[string]any{"Volumes": []any{map[string]any{"Name": lateAnon}, map[string]any{"Name": appAnon},
				map[string]any{"Name": sandboxAnon, "CreatedAt": "2026-12-30T11:00:00+01:00", "Labels": map[string]any{anonymousLabel: ""}}}}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	cli, err := newDockerClient("tcp://" + srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	snap, err := cli.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Volumes) != 3 {
		t.Fatalf("volumes = %+v; want all three", snap.Volumes)
	}
	dropSandboxes(snap)
	if len(snap.Volumes) != 1 || snap.Volumes[0].Name != appAnon {
		t.Errorf("volumes = %+v; want %s alone", snap.Volumes, appAnon)
	}
}

// TestUnclaimedVolumesWait lists volumes that no container mounts: only one
// that Docker has just named may belong to a container not listed yet.
func TestUnclaimedVolumesWait(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	recent, old := now.Add(-2*time.Second).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339)
	anonymous := map[string]string{anonymousLabel: ""}
	volumes := []VolumeInfo{
		{Name: "recent-anonymous", Created: recent, Labels: anonymous},
		{Name: "recent-mounted", Created: recent, Labels: anonymous},
		{Name: "recent-named", Created: recent},
		{Name: "old-anonymous", Created: old, Labels: anonymous},
		{Name: "undated-anonymous", Labels: anonymous},
	}
	for _, c := range []struct {
		name string
		now  time.Time
		want []string
	}{
		{"engine clock known", now, []string{"recent-mounted", "recent-named", "old-anonymous", "undated-anonymous"}},
		{"engine clock unknown", time.Time{}, []string{"recent-anonymous", "recent-mounted", "recent-named", "old-anonymous", "undated-anonymous"}},
	} {
		s := &Snapshot{
			Containers: []ContainerInfo{{Name: "app", Mounts: []MountInfo{{Type: "volume", Name: "recent-mounted"}}}},
			Volumes:    slices.Clone(volumes),
			engineTime: c.now,
		}
		dropSandboxes(s)
		var got []string
		for _, v := range s.Volumes {
			got = append(got, v.Name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: volumes = %v; want %v", c.name, got, c.want)
		}
	}
}
