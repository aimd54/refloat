// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/collect/dockercol"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

// TestCollectorLeavesSandboxOut runs the Docker collector before, during
// and after a sandbox built by the drill runner beside a running app.
func TestCollectorLeavesSandboxOut(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not on PATH")
	}
	ctx := t.Context()
	for _, image := range []string{DefaultUtilityImage, DefaultPostgresImage} {
		if err := docker.EnsureImage(ctx, image); err != nil {
			t.Fatal(err)
		}
	}
	cli := func(stdin string, args ...string) {
		t.Helper()
		cmd := exec.Command("docker", args...)
		cmd.Stdin = strings.NewReader(stdin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, out)
		}
	}

	// The app runs an image that compose built, so that every container of
	// the image inherits the project and service labels.
	id := fmt.Sprintf("inventory-%d", time.Now().UnixNano())
	app, base := "rf-test-"+id, DrillPrefix+id
	cli("FROM "+DefaultUtilityImage+"\nLABEL com.docker.compose.project="+app+" com.docker.compose.service=web\n",
		"build", "-q", "-t", app, "-")
	t.Cleanup(func() { cli("", "image", "rm", app) })
	cli("", "run", "-d", "--name", app+"-web-1", "-v", app+"-data:/data", app, "sleep", "600")
	t.Cleanup(func() {
		cli("", "rm", "-f", app+"-web-1")
		cli("", "volume", "rm", app+"-data")
	})

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.DiscardHandler)
	g := graph.New(st)
	collector, mapper := dockercol.New(st, g, log), mapping.New(st, g, log)

	// check collects once and asserts that the inventory holds the app as
	// it runs, and nothing named after the sandbox or in extra.
	check := func(when string, extra ...string) {
		t.Helper()
		if _, err := collector.Run(ctx); err != nil {
			t.Fatal(err)
		}
		if err := mapper.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		ents, err := st.ListEntities(store.EntityFilter{IncludeDeleted: true})
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, e := range ents {
			_, name, _ := strings.Cut(e.NaturalKey, "/")
			if strings.Contains(name, base) || slices.ContainsFunc(extra, func(v string) bool { return name == "volume/"+v }) {
				t.Errorf("%s: %s %s is recorded", when, e.Kind, name)
			}
			if name == "container/"+app+"/web/1" {
				var attrs struct{ Name, State string }
				if err := json.Unmarshal(e.Attrs, &attrs); err != nil || attrs.Name != app+"-web-1" || attrs.State != "running" {
					t.Errorf("%s: the app's container is %+v, %v", when, attrs, err)
				}
			}
			found[name] = e.DeletedAt == nil
		}
		for _, want := range []string{"container/" + app + "/web/1", "volume/" + app + "-data", "compose/" + app} {
			if !found[want] {
				t.Errorf("%s: %s is not live in the graph", when, want)
			}
		}
		services, err := st.ListServices()
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, svc := range services {
			names = append(names, svc.Name)
			if strings.Contains(svc.Name, base) {
				t.Errorf("%s: service %s is recorded", when, svc.Name)
			}
		}
		if !slices.Contains(names, app) {
			t.Errorf("%s: services = %v; want %s among them", when, names, app)
		}
		changes, err := st.ListGraphChanges(store.ChangeFilter{})
		if err != nil {
			t.Fatal(err)
		}
		appeared := 0
		for _, c := range changes {
			if strings.Contains(c.Label, base) {
				t.Errorf("%s: timeline has %s %s", when, c.ChangeType, c.Label)
			}
			if strings.Contains(c.Label, "/container/"+app+"/") && c.ObjectType == "entity" {
				appeared++
			}
		}
		if appeared != 1 {
			t.Errorf("%s: the app's container has %d timeline rows; want 1", when, appeared)
		}
	}
	check("before the drill")

	bg := context.Background()
	netName, volName := base+"-net", base+"-v0"
	if _, err := docker.CreateNetwork(ctx, netName); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = docker.RemoveNetwork(bg, netName) }()
	if err := docker.CreateVolume(ctx, volName); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = docker.RemoveVolume(bg, volName) }()
	mounts := []VolumeMount{{Volume: volName, Dest: "/data"}}
	var anonymous, created []string
	remove := func() {
		for _, id := range created {
			if err := docker.RemoveContainer(bg, id); err != nil {
				t.Errorf("remove container: %v", err)
			}
		}
		created = nil
	}
	defer remove()
	for _, spec := range []ContainerSpec{
		{Name: base + "-util", Image: DefaultUtilityImage, Entrypoint: []string{"sleep", "600"}, Network: netName, Mounts: mounts},
		{Name: base + "-web", Image: app, Entrypoint: []string{"sleep", "600"}, Network: netName, Aliases: []string{"web"}, Mounts: mounts},
		// Its image declares a VOLUME that no mount covers.
		{Name: base + "-pg", Image: DefaultPostgresImage, Entrypoint: []string{"sleep", "600"}, Network: netName},
	} {
		id, err := docker.CreateContainer(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		created = append(created, id)
		if err := docker.StartContainer(ctx, id); err != nil {
			t.Fatal(err)
		}
		insp, err := docker.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range insp.Container.Mounts {
			if m.Name != volName {
				anonymous = append(anonymous, m.Name)
			}
		}
	}
	if len(anonymous) != 1 {
		t.Fatalf("anonymous volumes = %v; want the one of the PostgreSQL image", anonymous)
	}
	check("during the drill", anonymous...)
	remove()
	check("after the drill", anonymous...)
}
