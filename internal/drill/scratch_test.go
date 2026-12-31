// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/store"
)

// damages lists the parts of a repository to damage, by kind. A borg segment
// holds data and metadata alike, and borg rebuilds a lost index.
var damages = map[string][]string{
	backup.KindRestic: {"index", "metadata", "data"},
	backup.KindBorg:   {"data"},
	backup.KindKopia:  {"index", "metadata", "data"},
}

// damagedFiles returns the files that hold a part of the repository.
func damagedFiles(t *testing.T, h *harness, kind, part string) []string {
	t.Helper()
	pattern := map[string]string{
		"restic index": "index/*", "restic metadata": "data/*/*",
		"borg data":   "data/0/*",
		"kopia index": "x*/*/*.f", "kopia metadata": "q*/*/*.f", "kopia data": "p*/*/*.f",
	}[kind+" "+part]
	if kind == backup.KindRestic && part == "data" {
		pattern = resticDataPack(t, h)
	}
	found, err := filepath.Glob(filepath.Join(h.dir, "repo", pattern))
	if err != nil || len(found) == 0 {
		t.Fatalf("no files for the %s of a %s repository (%v)", part, kind, err)
	}
	if kind == backup.KindRestic && part == "metadata" {
		data := filepath.Base(resticDataPack(t, h))
		kept := found[:0]
		for _, name := range found {
			if filepath.Base(name) != data {
				kept = append(kept, name)
			}
		}
		found = kept
	}
	return found
}

// scramble changes every byte after the first 16 and returns a function that
// puts the file back.
func scramble(t *testing.T, name string) (restore func()) {
	t.Helper()
	sound, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	bad := append([]byte(nil), sound...)
	for i := 16; i < len(bad); i++ {
		bad[i] ^= 0xff
	}
	write := func(content []byte) {
		if err := os.Chmod(name, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(bad)
	return func() { write(sound) }
}

// expectDamageFound runs the level twice on the sound repository, which
// fills any cache that outlives a run, then with each part damaged.
func expectDamageFound(t *testing.T, h *harness, kind string, level int) {
	t.Helper()
	for range 2 {
		if run := h.runDrill(t, level); run.Status != "passed" {
			t.Fatalf("L%d on the sound repository = %s: %s", level, run.Status, run.Summary)
		}
	}
	for _, part := range damages[kind] {
		var restores []func()
		for _, name := range damagedFiles(t, h, kind, part) {
			restores = append(restores, scramble(t, name))
		}
		run := h.runDrill(t, level)
		if run.Status != "failed" || run.FailureKind != FailIntegrity && (part != "data" || run.FailureKind != FailRestore) {
			t.Errorf("L%d with damaged %s = %s/%s; want a failure about damaged data (%s)", level, part, run.Status, run.FailureKind, run.Summary)
		}
		for _, restore := range restores {
			restore()
		}
	}
	if run := h.runDrill(t, level); run.Status != "passed" {
		t.Errorf("L%d on the repaired repository = %s: %s", level, run.Status, run.Summary)
	}
}

func TestL2ReadsTheRepositoryNotACache(t *testing.T) {
	for _, kind := range backup.Kinds {
		t.Run(kind, func(t *testing.T) {
			expectDamageFound(t, kindHarness(t, kind), kind, 2)
		})
	}
}

// newWebHarness backs up one directory, a page and a database dump, with the
// tool of kind, for a stack of one web server.
func newWebHarness(t *testing.T, kind string) *harness {
	t.Helper()
	dir := t.TempDir()
	lab := filepath.Join(dir, "lab")
	if err := os.MkdirAll(filepath.Join(lab, "html"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"index.html": "<h1>demo</h1>", "nightly.sql": fixtureDump} {
		if err := os.WriteFile(filepath.Join(lab, "html", name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w := &harness{dir: dir}
	repo := filepath.Join(dir, "repo")
	switch kind {
	case backup.KindRestic:
		w.writer(t, kind, "init")
	case backup.KindBorg:
		w.writer(t, kind, "init", "--encryption=repokey", repo)
	case backup.KindKopia:
		w.writer(t, kind, "repository", "create", "filesystem", "--path", repo, "--cache-directory="+filepath.Join(dir, "wcache"))
	}
	w.backUp(t, kind, lab)
	nodes := func(lab string) []l4Node {
		return []l4Node{{key: "e1/container/demo/web/1", attrs: map[string]any{
			"name": "demo-web-1", "image": "nginx:1.27-alpine", "repo_digest": nginxTestImage,
			"state": "running", "compose_project": "demo", "compose_service": "web",
			"mounts": []map[string]any{
				{"type": "bind", "source": filepath.Join(lab, "html"), "destination": "/usr/share/nginx/html", "rw": false},
			},
			"ports": []map[string]any{{"proto": "tcp", "container_port": 80}},
		}}}
	}
	return newL4RepoHarness(t, dir, lab, kind, repo, nodes, []string{"html"})
}

func TestSandboxDrillsReadTheRepositoryNotACache(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	for _, kind := range backup.Kinds {
		for _, level := range []int{3, 4} {
			t.Run(fmt.Sprintf("%s, L%d", kind, level), func(t *testing.T) {
				expectDamageFound(t, newWebHarness(t, kind), kind, level)
			})
		}
	}
}

// The caches of a run live in its workspace, without the repository's
// password, and go with it.
func TestDrillCacheIsPrivateToTheRun(t *testing.T) {
	for _, kind := range backup.Kinds {
		t.Run(kind, func(t *testing.T) {
			h := kindHarness(t, kind)
			var files int
			h.engine.SetProgress(func(step, _, _ string) {
				if step != "cache" {
					return
				}
				err := filepath.WalkDir(filepath.Join(h.engine.dataDir, scratchDir), func(p string, d os.DirEntry, err error) error {
					if err != nil || !d.Type().IsRegular() || !strings.Contains(p, "/"+toolStateDir+"/") {
						return err
					}
					files++
					raw, err := os.ReadFile(p)
					if strings.Contains(string(raw), repoPassword) {
						t.Errorf("%s holds the repository's password", p)
					}
					return err
				})
				if err != nil {
					t.Error(err)
				}
			})
			for level := 1; level <= 2; level++ {
				files = 0
				run := h.runDrill(t, level)
				var m struct {
					Bytes int64 `json:"tool_cache_bytes"`
				}
				if err := json.Unmarshal(run.Metrics, &m); err != nil {
					t.Fatal(err)
				}
				// "restic check" removes the cache it uses.
				filled := files > 0 && m.Bytes > 0 || kind == backup.KindRestic && level == 1
				if run.Status != "passed" || !filled {
					t.Errorf("L%d = %s with %d cache files of %d bytes; want a pass that filled a cache of its own (%s)", level, run.Status, files, m.Bytes, run.Summary)
				}
				if left, err := os.ReadDir(filepath.Join(h.engine.dataDir, scratchDir)); err != nil || len(left) != 0 {
					t.Errorf("L%d left %v behind (%v)", level, left, err)
				}
			}
		})
	}
}

func TestStartRemovesTheScratchOfInterruptedDrills(t *testing.T) {
	h := newHarness(t, repoPassword, nil)
	d, err := h.st.CreateDrill(h.svcID, 2, DefaultSchedule(2), nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := h.st.CreateDrillRun(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.engine.created = store.Now()
	current, err := h.st.CreateDrillRun(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(h.engine.dataDir, scratchDir)
	for _, id := range []string{interrupted.ID, current.ID, "unknown"} {
		if err := os.MkdirAll(filepath.Join(root, id, toolStateDir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(h.dir, "no-docker.sock"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.engine.Start(ctx)
	left, err := os.ReadDir(root)
	if err != nil || len(left) != 1 || left[0].Name() != current.ID {
		t.Errorf("left %v, %v; want only the workspace of run %s", left, err, current.ID)
	}
}
