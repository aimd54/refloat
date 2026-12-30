// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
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

// inventory is what the store records, keyed so that two readings compare.
type inventory struct {
	hash     string
	graph    map[string]string // live entities and edges, to their stable content
	services map[string]string // name to the natural keys of the members
	changes  map[int64]string  // timeline rows
	all      []string          // every row, soft-deleted ones included
}

func readInventory(st *store.Store, g *graph.Service) (inventory, error) {
	inv := inventory{graph: map[string]string{}, services: map[string]string{}, changes: map[int64]string{}}
	var err error
	if inv.hash, _, _, err = g.ComputeHash(); err != nil {
		return inv, err
	}
	ents, err := st.ListEntities(store.EntityFilter{IncludeDeleted: true})
	if err != nil {
		return inv, err
	}
	refs := map[string]string{}
	for _, e := range ents {
		refs[e.ID] = e.Kind + " " + e.NaturalKey
		inv.all = append(inv.all, fmt.Sprintf("entity %s %s", refs[e.ID], e.Attrs))
		if e.DeletedAt == nil {
			inv.graph[refs[e.ID]] = string(e.Attrs)
		}
	}
	edges, err := st.ListEdges(store.EdgeFilter{IncludeDeleted: true})
	if err != nil {
		return inv, err
	}
	for _, e := range edges {
		key := fmt.Sprintf("%s -%s/%s-> %s", refs[e.Src], e.Kind, e.Provenance, refs[e.Dst])
		inv.all = append(inv.all, "edge "+key+" "+e.Explanation)
		if e.DeletedAt == nil {
			inv.graph[key] = e.RuleID + " " + e.Explanation
		}
	}
	services, err := st.ListServices()
	if err != nil {
		return inv, err
	}
	for _, svc := range services {
		members, err := st.ServiceMembers(svc.ID)
		if err != nil {
			return inv, err
		}
		var keys []string
		for _, m := range members {
			keys = append(keys, m.NaturalKey)
		}
		inv.services[svc.Name] = strings.Join(keys, " ")
		inv.all = append(inv.all, fmt.Sprintf("service %s: %s", svc.Name, inv.services[svc.Name]))
	}
	changes, err := st.ListGraphChanges(store.ChangeFilter{})
	if err != nil {
		return inv, err
	}
	for _, c := range changes {
		inv.changes[c.ID] = fmt.Sprintf("timeline %s %s %s %s", c.ChangeType, c.Kind, c.Label, c.Detail)
		inv.all = append(inv.all, inv.changes[c.ID])
	}
	return inv, nil
}

// changed lists the entries that differ between two readings.
func changed[K comparable](before, after map[K]string) []string {
	var out []string
	for k, v := range before {
		if now, ok := after[k]; !ok {
			out = append(out, fmt.Sprintf("gone: %v %s", k, v))
		} else if now != v {
			out = append(out, fmt.Sprintf("changed: %v %s -> %s", k, v, now))
		}
	}
	for k, v := range after {
		if _, ok := before[k]; !ok {
			out = append(out, fmt.Sprintf("new: %v %s", k, v))
		}
	}
	return out
}

// TestCollectorRunsDuringL4Drill keeps the Docker collector and the mapper
// running while the service of a running app goes through a whole L4 drill.
func TestCollectorRunsDuringL4Drill(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not on PATH")
	}
	ctx := t.Context()
	for _, image := range []string{nginxTestImage, DefaultPostgresImage} {
		if err := docker.EnsureImage(ctx, image); err != nil {
			t.Fatal(err)
		}
	}
	cli := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("docker %s: %v\n%s", args[0], err, out)
		}
	}

	app := fmt.Sprintf("rf-test-scan-%d", time.Now().UnixNano())
	var lab string
	h := newL4FixtureWith(t, func(dir string) {
		lab = dir
		for name, content := range map[string]string{
			"html/drill-proof.html": "<p>resurrected</p>",
			"dumps/demoapp.sql":     fixtureDump,
		} {
			p := filepath.Join(lab, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}, func(string) []l4Node { return nil }, nil)
	h.engine.SetProbes(l4ProbeLib(t, "> 0", "/drill-proof.html"))

	cli("network", "create", app+"-net")
	t.Cleanup(func() { cli("network", "rm", app+"-net") })
	cli("volume", "create", app+"-pgdata")
	t.Cleanup(func() { cli("volume", "rm", app+"-pgdata") })
	run := func(service string, args ...string) {
		t.Helper()
		name := app + "-" + service + "-1"
		t.Cleanup(func() { cli("rm", "-f", "-v", name) })
		cli(append([]string{"run", "-d", "--name", name, "--network", app + "-net",
			"--label", "com.docker.compose.project=" + app, "--label", "com.docker.compose.service=" + service}, args...)...)
	}
	run("db", "-e", "POSTGRES_USER=demo", "-e", "POSTGRES_DB=demoapp", "-e", "POSTGRES_PASSWORD=example",
		"-v", app+"-pgdata:/var/lib/postgresql/data", DefaultPostgresImage)
	run("web", "--label", "com.docker.compose.depends_on=db:service_started:false",
		"-v", filepath.Join(lab, "html")+":/usr/share/nginx/html:ro", nginxTestImage)

	log := slog.New(slog.DiscardHandler)
	collector, mapper := dockercol.New(h.st, h.g, log), mapping.New(h.st, h.g, log)
	scan := func() (inventory, error) {
		if _, err := collector.Run(ctx); err != nil {
			return inventory{}, err
		}
		if err := mapper.Refresh(ctx); err != nil {
			return inventory{}, err
		}
		return readInventory(h.st, h.g)
	}
	// The app's own rows carry its name, or the lab's path for its bind mount.
	ofApp := func(row string) bool { return strings.Contains(row, app) || strings.Contains(row, lab) }

	before, err := scan()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"container/" + app + "/db/1", "container/" + app + "/web/1", "compose/" + app,
		"network/" + app + "-net", "volume/" + app + "-pgdata", "bind/" + filepath.Join(lab, "html"),
	} {
		found := false
		for key := range before.graph {
			found = found || !strings.Contains(key, "->") && strings.HasSuffix(key, "/"+want)
		}
		if !found {
			t.Fatalf("%s is not in the inventory before the drill", want)
		}
	}
	if members := strings.Fields(before.services[app]); len(members) != 2 {
		t.Fatalf("members of %s = %v; want its two containers", app, members)
	}
	svc, err := h.st.ServiceByName(app)
	if err != nil || svc == nil {
		t.Fatalf("service %s: %v, %v", app, svc, err)
	}
	h.svcID = svc.ID
	for _, dir := range []string{"html", "dumps"} {
		subject := mapping.Subject{RepoID: h.repoID, Path: filepath.Join(lab, dir)}.String()
		if err := h.st.CreateAssertedMapping(svc.ID, "backup_path", subject, "test fixture"); err != nil {
			t.Fatal(err)
		}
	}

	// sandbox reads the drill containers on the engine, by id, and the
	// names of the volumes they mount.
	type sandboxContainer struct {
		name    string
		volumes []string
	}
	sandbox := func() (map[string]sandboxContainer, error) {
		res, err := docker.cli.ContainerList(ctx, client.ContainerListOptions{
			All: true, Filters: client.Filters{"label": {DrillLabel + "=true": true}},
		})
		if err != nil {
			return nil, err
		}
		out := map[string]sandboxContainer{}
		for _, item := range res.Items {
			ct := sandboxContainer{name: strings.TrimPrefix(strings.Join(item.Names, ","), "/")}
			for _, m := range item.Mounts {
				if m.Name != "" {
					ct.volumes = append(ct.volumes, m.Name)
				}
			}
			out[item.ID] = ct
		}
		return out, nil
	}

	// A container listed both before and after a scan was there all along.
	seen, during := map[string]sandboxContainer{}, map[string]int{}
	scans := 0
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			first, err := sandbox()
			if err != nil {
				t.Errorf("list drill containers: %v", err)
				return
			}
			inv, err := scan()
			if err != nil {
				t.Errorf("scan %d: %v", scans, err)
				return
			}
			last, err := sandbox()
			if err != nil {
				t.Errorf("list drill containers: %v", err)
				return
			}
			scans++
			for id, ct := range first {
				seen[id] = ct
				if _, ok := last[id]; ok {
					during[ct.name]++
				}
			}
			for id, ct := range last {
				seen[id] = ct
			}
			for _, diff := range changed(before.graph, inv.graph) {
				if ofApp(diff) {
					t.Errorf("scan %d, drill containers %v: %s", scans, first, diff)
				}
			}
		}
	}()
	drillRun := func() store.DrillRun {
		defer func() { close(stop); <-done }()
		return h.runDrill(t, 4)
	}()
	if drillRun.Status != "passed" {
		t.Fatalf("L4 = %s (%s): %s", drillRun.Status, drillRun.FailureKind, drillRun.Summary)
	}

	base := DrillPrefix + "l4-" + drillRun.DrillID[:8]
	for _, name := range []string{base + "-util", base + "-db", base + "-web"} {
		if during[name] == 0 {
			t.Errorf("no scan ran while %s existed; %d scans, containers %v", name, scans, during)
		}
	}
	// Other drills on the engine are not this test's to judge.
	marks, anonymous := []string{base}, 0
	for id, ct := range seen {
		if !strings.HasPrefix(ct.name, base) {
			continue
		}
		marks = append(marks, id)
		for _, v := range ct.volumes {
			if !strings.HasPrefix(v, base) {
				anonymous++
				marks = append(marks, v)
			}
		}
	}
	if anonymous != 1 {
		t.Errorf("anonymous volumes seen in the sandbox = %d; want the one of the PostgreSQL image", anonymous)
	}
	left, err := sandbox()
	if err != nil {
		t.Fatal(err)
	}
	for id, ct := range left {
		if strings.HasPrefix(ct.name, base) {
			t.Errorf("%s (%s) outlived the drill", ct.name, id)
		}
	}

	after, err := scan()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range after.all {
		if slices.ContainsFunc(marks, func(m string) bool { return strings.Contains(row, m) }) {
			t.Errorf("the sandbox is recorded: %s", row)
		}
	}
	if after.services[app] != before.services[app] {
		t.Errorf("members of %s = %q; want %q", app, after.services[app], before.services[app])
	}
	// Only objects that are neither the app's nor the sandbox's may differ.
	graphDiff := changed(before.graph, after.graph)
	for _, diff := range slices.Concat(graphDiff, changed(before.changes, after.changes)) {
		if ofApp(diff) {
			t.Errorf("the drill changed the app's inventory: %s", diff)
		} else {
			t.Logf("changed on the engine beside the test: %s", diff)
		}
	}
	if after.hash != before.hash && len(graphDiff) == 0 {
		t.Errorf("graph hash = %s; want %s, no entity or edge differs", after.hash, before.hash)
	}
	t.Logf("%d scans, by drill container present throughout: %v; graph hash unchanged: %t", scans, during, after.hash == before.hash)
}
