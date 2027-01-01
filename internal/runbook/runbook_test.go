// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package runbook

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/store"
)

const appDataPath = "/var/lib/docker/volumes/app_data/_data"

// fixture builds a small but complete lab: one host, one network, an
// "app" project (web + db) exposing a port, a standalone redis that app
// depends on, a mapped + snapshotted backup, and passed L1/L2 drills.
func fixture(t *testing.T, now time.Time) (*Generator, *store.Store, string) {
	t.Helper()
	dataDir := t.TempDir()
	st, err := store.Open(filepath.Join(dataDir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	g := graph.New(st)
	ts := store.Now()

	mustNode := func(kind, nk string, attrs any) string {
		t.Helper()
		id, err := g.UpsertNode(ts, kind, nk, "docker:e1", attrs)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	mustNode(graph.KindHost, "e1/host", map[string]any{
		"name": "lab-host", "os": "linux", "arch": "amd64",
		"runtime": "docker", "server_version": "29.0.0",
		"ncpu": 8, "mem_bytes": int64(16 << 30),
	})
	mustNode(graph.KindNetwork, "e1/network/frontend", map[string]any{
		"driver": "bridge", "subnets": []string{"172.20.0.0/16"},
	})

	webID := mustNode(graph.KindContainer, "e1/container/app/web/1", map[string]any{
		"name": "app-web-1", "compose_project": "app", "compose_service": "web",
		"image": "ghcr.io/example/web:1.0", "repo_digest": "ghcr.io/example/web@sha256:abcd",
		"env": []string{"DB_PASSWORD=[REDACTED]"},
		"mounts": []map[string]any{
			{"type": "volume", "name": "app_data", "source": "app_data", "destination": "/data", "rw": true},
		},
	})
	dbID := mustNode(graph.KindContainer, "e1/container/app/db/1", map[string]any{
		"name": "app-db-1", "compose_project": "app", "compose_service": "db",
		"image": "postgres:16", "repo_digest": "postgres@sha256:beef",
		"mounts": []map[string]any{
			{"type": "volume", "name": "app_pgdata", "source": "app_pgdata", "destination": "/var/lib/postgresql/data", "rw": true},
		},
	})
	redisID := mustNode(graph.KindContainer, "e1/container/redis", map[string]any{
		"name": "redis", "image": "redis:7", "repo_digest": "redis@sha256:cafe",
	})
	epID := mustNode(graph.KindEndpoint, "e1/endpoint/0.0.0.0/8080/tcp", map[string]any{
		"host_ip": "0.0.0.0", "host_port": 8080, "proto": "tcp", "container_port": 8080,
	})

	mustEdge := func(src, dst, kind string) {
		t.Helper()
		if err := g.UpsertEdge(ts, graph.EdgeInput{
			Src: src, Dst: dst, Kind: kind,
			Provenance: graph.ProvObserved, Source: "docker:e1", Confidence: 1,
			RuleID: "test",
		}); err != nil {
			t.Fatal(err)
		}
	}
	mustEdge(webID, epID, graph.EdgeExposes)
	mustEdge(redisID, epID, graph.EdgeExposes)    // declares the same host port
	mustEdge(webID, dbID, graph.EdgeDependsOn)    // intra-service: must not create a cycle
	mustEdge(webID, redisID, graph.EdgeDependsOn) // cross-service: app boots after redis

	app, _, err := st.EnsureServiceAuto("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceServiceMembers(app.ID, []string{webID, dbID}); err != nil {
		t.Fatal(err)
	}
	redis, _, err := st.EnsureServiceAuto("redis")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceServiceMembers(redis.ID, []string{redisID}); err != nil {
		t.Fatal(err)
	}

	// Backup: repo + confirmed mapping + a covering snapshot 2h old.
	repo, err := st.CreateBackupRepo("restic", "/backups/repo1", nil)
	if err != nil {
		t.Fatal(err)
	}
	subj := mapping.Subject{RepoID: repo.ID, Path: appDataPath}.String()
	if err := st.CreateAssertedMapping(app.ID, "backup_path", subj, "test"); err != nil {
		t.Fatal(err)
	}
	mustNode(graph.KindBackupSnapshot, "restic//backups/repo1@abc123", map[string]any{
		"time":  now.Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		"paths": []string{appDataPath},
	})

	// Passed drills: L1 (integrity) and L2 (sample restore with estimate).
	passDrill(t, st, app.ID, 1, nil)
	passDrill(t, st, app.ID, 2, json.RawMessage(`{"full_restore_estimate_s":120}`))

	if err := st.PutSetting("emergency.facts", map[string]string{
		"password_manager_location": "printed sheet in the fire safe",
	}); err != nil {
		t.Fatal(err)
	}

	mapper := mapping.New(st, g, slog.New(slog.DiscardHandler))
	gen := New(st, g, mapper, score.New(st), dataDir)
	return gen, st, dataDir
}

func passDrill(t *testing.T, st *store.Store, svcID string, level int, metrics json.RawMessage) {
	t.Helper()
	d, err := st.CreateDrill(svcID, level, "0 3 * * *", nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateDrillRun(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	rto := int64(90 * 1000)
	if err := st.FinishDrillRun(run.ID, "passed", "", &rto, metrics, "", "ok"); err != nil {
		t.Fatal(err)
	}
}

func TestGenerate(t *testing.T) {
	now := time.Now()
	gen, _, _ := fixture(t, now)
	doc, err := gen.Generate(now)
	if err != nil {
		t.Fatal(err)
	}

	if doc.TotalServices != 2 || doc.Verified != 1 {
		t.Errorf("verified/total = %d/%d; want 1/2", doc.Verified, doc.TotalServices)
	}
	if doc.LabScore <= 0 {
		t.Errorf("lab score = %d; want > 0", doc.LabScore)
	}
	if doc.GraphHash == "" {
		t.Error("graph hash missing")
	}

	// Boot order: redis (no deps) before app; the intra-service web→db
	// edge must not distort layering.
	if len(doc.BootOrder) != 2 ||
		strings.Join(doc.BootOrder[0].Services, ",") != "redis" ||
		strings.Join(doc.BootOrder[1].Services, ",") != "app" {
		t.Errorf("boot order = %+v", doc.BootOrder)
	}

	if len(doc.Endpoints) != 1 || doc.Endpoints[0].Service != "app, redis" {
		t.Errorf("endpoints = %+v; want one that names both services", doc.Endpoints)
	}

	var app ServiceChapter
	for _, ch := range doc.Services {
		if ch.Name == "app" {
			app = ch
		}
	}
	if !app.BackupMapped || app.BackupRepoURI != "/backups/repo1" {
		t.Errorf("backup facts = %+v", app)
	}
	if app.RPOBreach {
		t.Errorf("2h-old snapshot within silver policy flagged as breach: %s", app.RPOText)
	}
	if len(app.Stamps) != 2 || app.Stamps[0].Level != 1 || app.Stamps[1].Level != 2 {
		t.Errorf("stamps = %+v", app.Stamps)
	}
	if app.FullRestoreEst != "2m0s" {
		t.Errorf("full restore estimate = %q; want 2m0s", app.FullRestoreEst)
	}
	if app.RestoreDataStep == "" || !strings.Contains(app.RestoreDataStep, appDataPath) {
		t.Errorf("restore step = %q", app.RestoreDataStep)
	}
	if strings.Contains(app.ComposeYAML, "[REDACTED]") {
		t.Error("redacted marker leaked into compose output")
	}

	if doc.Emergency.PasswordManager != "printed sheet in the fire safe" {
		t.Errorf("emergency facts not merged: %+v", doc.Emergency)
	}
	if len(doc.Emergency.BackupLocations) != 1 {
		t.Errorf("backup locations = %v", doc.Emergency.BackupLocations)
	}
}

func TestRenderContentAndDeterminism(t *testing.T) {
	now := time.Now()
	gen, _, _ := fixture(t, now)
	doc, err := gen.Generate(now)
	if err != nil {
		t.Fatal(err)
	}
	md, err := gen.Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	out := string(md)

	for _, want := range []string{
		"Recovery Runbook",
		"printed sheet in the fire safe",
		"`/backups/repo1`",
		"L1: Repo integrity",
		"L2: Sample restore",
		"ghcr.io/example/web@sha256:abcd",
		"restic restore latest --target /restore/app",
		"```mermaid",
		"**Layer 1:** `redis`",
		"Never verified", // redis has no stamps
		doc.GraphHash,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered runbook missing %q", want)
		}
	}

	doc2, err := gen.Generate(now)
	if err != nil {
		t.Fatal(err)
	}
	md2, err := gen.Render(doc2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(md, md2) {
		t.Error("render is not deterministic for identical state")
	}
}

func TestRenderHTML(t *testing.T) {
	now := time.Now()
	gen, st, _ := fixture(t, now)
	// A lab name carrying markup proves html/template escaping.
	if err := st.PutSetting("runbook.lab", map[string]string{"name": "<b>Lab</b>"}); err != nil {
		t.Fatal(err)
	}
	doc, err := gen.Generate(now)
	if err != nil {
		t.Fatal(err)
	}
	html, err := gen.RenderHTML(doc)
	if err != nil {
		t.Fatal(err)
	}
	out := string(html)

	for _, want := range []string{
		"<!doctype html>",
		"@media print",
		"page-break", // the emergency card prints as its own first page
		"1. Emergency card",
		"printed sheet in the fire safe",
		"ghcr.io/example/web@sha256:abcd",
		"docker compose up -d",
		"Save as PDF",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("HTML runbook missing %q", want)
		}
	}

	// Interpolated lab data is escaped, never emitted as raw markup.
	if !strings.Contains(out, "&lt;b&gt;Lab&lt;/b&gt;") {
		t.Error("lab name was not HTML-escaped")
	}
	if strings.Contains(out, "<b>Lab</b>") {
		t.Error("raw markup leaked into HTML output (injection risk)")
	}

	// Self-contained: no external resource-loading constructs.
	for _, bad := range []string{"<script", "<link ", "@import", "src="} {
		if strings.Contains(out, bad) {
			t.Errorf("HTML runbook is not self-contained: found %q", bad)
		}
	}

	html2, err := gen.RenderHTML(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(html, html2) {
		t.Error("RenderHTML is not deterministic for identical state")
	}
}

func TestUserTemplateOverride(t *testing.T) {
	now := time.Now()
	gen, _, dataDir := fixture(t, now)
	tdir := filepath.Join(dataDir, "templates")
	if err := os.MkdirAll(tdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tdir, "runbook.md.tmpl"), []byte("CUSTOM {{.LabName}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := gen.Generate(now)
	if err != nil {
		t.Fatal(err)
	}
	md, err := gen.Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if string(md) != "CUSTOM Homelab" {
		t.Errorf("override not used: %q", md)
	}
}

func TestExport(t *testing.T) {
	now := time.Now()
	gen, st, dataDir := fixture(t, now)
	exp, err := gen.Export(now)
	if err != nil {
		t.Fatal(err)
	}
	if exp.Path != filepath.Join(dataDir, "exports", exp.ID) {
		t.Errorf("export path = %q", exp.Path)
	}
	md, err := os.ReadFile(filepath.Join(exp.Path, "runbook.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md), exp.GraphHash) {
		t.Error("runbook.md does not carry its graph hash")
	}
	htmlBytes, err := os.ReadFile(filepath.Join(exp.Path, "runbook.html"))
	if err != nil {
		t.Fatalf("runbook.html not written: %v", err)
	}
	if !strings.Contains(string(htmlBytes), "<!doctype html>") {
		t.Error("runbook.html is not an HTML document")
	}
	var gj struct {
		GraphHash string            `json:"graph_hash"`
		Nodes     []json.RawMessage `json:"nodes"`
		Edges     []json.RawMessage `json:"edges"`
	}
	raw, err := os.ReadFile(filepath.Join(exp.Path, "graph.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &gj); err != nil {
		t.Fatal(err)
	}
	if gj.GraphHash != exp.GraphHash || len(gj.Nodes) == 0 || len(gj.Edges) == 0 {
		t.Errorf("graph.json incomplete: hash=%q nodes=%d edges=%d", gj.GraphHash, len(gj.Nodes), len(gj.Edges))
	}

	listed, err := st.ListRunbookExports()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != exp.ID {
		t.Errorf("exports listed = %+v", listed)
	}
}

func TestRecentChangesSinceLastExport(t *testing.T) {
	now := time.Now()
	gen, st, _ := fixture(t, now)

	// Baseline export: nothing drifted "since" it, so the section is absent.
	if _, err := gen.Export(now); err != nil {
		t.Fatal(err)
	}
	baseline, err := gen.Generate(now)
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline.RecentChanges) != 0 {
		t.Errorf("baseline export already shows drift: %+v", baseline.RecentChanges)
	}

	// A change recorded after the baseline export must surface next time.
	if err := st.InsertGraphChange(store.GraphChange{
		CycleTS: store.Now(), Source: "docker:e1", ObjectType: "entity",
		ChangeType: "changed", Kind: graph.KindContainer, Label: "e1/container/app/web/1",
		Detail: json.RawMessage(`{"fields":["image"]}`),
	}); err != nil {
		t.Fatal(err)
	}

	doc, err := gen.Generate(now)
	if err != nil {
		t.Fatal(err)
	}
	if doc.ChangesSince == "" {
		t.Fatal("ChangesSince not set with a prior export present")
	}
	found := false
	for _, c := range doc.RecentChanges {
		if c.Label == "e1/container/app/web/1" && c.Type == "changed" && c.Detail == "image" {
			found = true
		}
	}
	if !found {
		t.Fatalf("recent changes missing the image change: %+v", doc.RecentChanges)
	}

	md, err := gen.Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	out := string(md)
	if !strings.Contains(out, "Changes since the previous export") {
		t.Error("rendered runbook missing the changes section")
	}
	if !strings.Contains(out, "e1/container/app/web/1") {
		t.Error("rendered changes section missing the changed entity")
	}
}

// TestGenerateShowsL4Evidence: the stamp of a full drill says what the
// drill checked.
func TestGenerateShowsL4Evidence(t *testing.T) {
	now := time.Now()
	gen, st, _ := fixture(t, now)
	app, _, err := st.EnsureServiceAuto("app")
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.CreateDrill(app.ID, 4, "0 5 1 * *", nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	run, err := st.CreateDrillRun(d.ID)
	if err != nil {
		t.Fatal(err)
	}
	note := "open port only: web (port 1883)"
	if err := st.FinishDrillRun(run.ID, "passed", "", nil, []byte(`{"evidence_note":"`+note+`"}`), "", ""); err != nil {
		t.Fatal(err)
	}
	doc, err := gen.Generate(now)
	if err != nil {
		t.Fatal(err)
	}
	md, err := gen.Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if want := "What the L4 drill checked: **" + note + "**"; !strings.Contains(string(md), want) {
		t.Errorf("runbook is missing %q", want)
	}
	html, err := gen.RenderHTML(doc)
	if err != nil {
		t.Fatal(err)
	}
	if want := "What the L4 drill checked: <b>" + note + "</b>"; !strings.Contains(string(html), want) {
		t.Errorf("HTML runbook is missing %q", want)
	}
}
