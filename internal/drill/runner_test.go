// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"cmp"
	"context"
	"os"
	"testing"

	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/store"
)

func TestRunnerResolution(t *testing.T) {
	h := newHarness(t, "correct-repo-password", nil)

	// With nothing configured, only the default local runner exists.
	if got := h.engine.Runners(); len(got) != 1 || got[0].Name != LocalRunner {
		t.Fatalf("default runners = %+v; want just %q", got, LocalRunner)
	}
	if host, ok := h.engine.runnerHost(""); !ok || host != "" {
		t.Errorf("empty runner = (%q,%v); want default local host", host, ok)
	}
	if !h.engine.ValidRunner("") || !h.engine.ValidRunner(LocalRunner) {
		t.Error("empty and local must be valid runners")
	}
	if h.engine.ValidRunner("ghost") {
		t.Error("unknown runner must be invalid")
	}

	// Configure a remote profile.
	if err := h.st.PutSetting("drill.runners", map[string]any{
		"profiles": []map[string]string{{"name": "box-b", "docker_host": "tcp://box-b:2375"}},
	}); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, p := range h.engine.Runners() {
		names[p.Name] = true
	}
	if !names[LocalRunner] || !names["box-b"] {
		t.Errorf("runners = %v; want local + box-b", names)
	}
	if host, ok := h.engine.runnerHost("box-b"); !ok || host != "tcp://box-b:2375" {
		t.Errorf("box-b host = (%q,%v)", host, ok)
	}
	if !h.engine.ValidRunner("box-b") {
		t.Error("box-b must be valid once configured")
	}

	// The default local runner honors the legacy drill.runner host.
	if err := h.st.PutSetting("drill.runner", map[string]string{"docker_host": "unix:///custom.sock"}); err != nil {
		t.Fatal(err)
	}
	if host, _ := h.engine.runnerHost(LocalRunner); host != "unix:///custom.sock" {
		t.Errorf("local host = %q; want the legacy drill.runner host", host)
	}

	// A profile name must not shadow-fail when duplicated with local.
	if err := h.st.PutSetting("drill.runners", map[string]any{
		"profiles": []map[string]string{{"name": "local", "docker_host": "tcp://nope"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.engine.Runners(); len(got) != 1 {
		t.Errorf("local duplicate should not add a second entry: %+v", got)
	}
}

// TestL4ViaNamedRunner proves the per-drill runner plumbing end to end: a
// named profile that resolves to the local daemon must drill identically
// to the default runner. (Real cross-network validation against a second
// box is a separate, manual step.)
func TestL4ViaNamedRunner(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()

	h := newL4Harness(t)
	h.engine.SetProbes(l4ProbeLib(t, "> 0", "/drill-proof.html"))

	// A profile with the address of the local daemon.
	if err := h.st.PutSetting("drill.runners", map[string]any{
		"profiles": []map[string]string{{"name": "box-local", "docker_host": cmp.Or(os.Getenv("DOCKER_HOST"), client.DefaultDockerHost)}},
	}); err != nil {
		t.Fatal(err)
	}

	d, err := h.st.CreateDrill(h.svcID, 4, DefaultSchedule(4), nil, "", "", "box-local")
	if err != nil {
		t.Fatal(err)
	}
	if d.Runner != "box-local" {
		t.Fatalf("drill runner = %q; want box-local", d.Runner)
	}
	// What a run cut short by a stop of the service leaves behind.
	base := sandboxBase(4, d.ID)
	if _, err := docker.CreateNetwork(context.Background(), base+"-net"); err != nil {
		t.Fatal(err)
	}
	if err := docker.CreateVolume(context.Background(), base+"-v0"); err != nil {
		t.Fatal(err)
	}
	h.engine.execute(d, "manual")

	runs, err := h.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1})
	if err != nil || len(runs) != 1 {
		t.Fatalf("drill runs: %v %v", runs, err)
	}
	if runs[0].Status != "passed" {
		t.Fatalf("L4 via named runner = %s (%s): %s", runs[0].Status, runs[0].FailureKind, runs[0].Summary)
	}

	left, err := docker.RemoveDrillObjects(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("leak check: %d drill objects remained", left)
	}
}
