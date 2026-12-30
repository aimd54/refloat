// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// openV5 creates a schema version 5 database from testdata/sandbox_v5.sql.
func openV5(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL DEFAULT '')`)
	for _, name := range []string{"0001_init", "0002_graph_source", "0003_drill_runner", "0004_graph_changes", "0005_repo_kinds"} {
		body, err := migrationsFS.ReadFile("migrations/" + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		exec(string(body))
	}
	exec(`INSERT INTO schema_migrations (version) VALUES (1), (2), (3), (4), (5)`)
	rows, err := os.ReadFile("testdata/sandbox_v5.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(string(rows))
	return db
}

func column(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMigrationDropsRecordedSandboxes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	old := openV5(t, path)

	// Every query yields one line per row, naming the objects it concerns.
	const ref = `(SELECT natural_key FROM entities WHERE id = `
	queries := map[string]string{
		"services":  `SELECT name || ' ' || COALESCE(display_name, '') || ' ' || tier || ' ' || origin FROM services`,
		"entities":  `SELECT natural_key || ' ' || attrs || ' ' || first_seen || COALESCE(deleted_at, '') FROM entities`,
		"members":   `SELECT name || ' ' || ` + ref + `entity_id) FROM service_members JOIN services ON id = service_id`,
		"mappings":  `SELECT name || ' ' || subject || ' ' || status FROM mappings m JOIN services s ON s.id = service_id`,
		"drills":    `SELECT name || ' ' || r.id FROM drill_runs r JOIN drills d ON d.id = drill_id JOIN services s ON s.id = service_id`,
		"edges":     `SELECT ` + ref + `src) || ' ' || kind || ' ' || ` + ref + `dst) || ' ' || COALESCE(deleted_at, '') FROM edges`,
		"timeline":  `SELECT id || ' ' || change_type || ' ' || label FROM graph_changes`,
		"snapshots": `SELECT hash FROM graph_snapshots`,
	}
	removed := func(line string) bool {
		for _, s := range []string{"rf-drill-l4-0123abcd", "rf-drill-l3-89abcdef", "/volume/" + strings.Repeat("a", 64)} {
			if strings.Contains(line, s) {
				return true
			}
		}
		return false
	}
	want := map[string][]string{}
	for name, q := range queries {
		all := column(t, old, q)
		want[name] = slices.DeleteFunc(slices.Clone(all), removed)
		if len(want[name]) == 0 || name != "snapshots" && len(want[name]) == len(all) {
			t.Fatalf("%s: %d rows, %d without a sandbox; the fixture must hold both", name, len(all), len(want[name]))
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	// The second pass opens a migrated database.
	for range 2 {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		for name, q := range queries {
			got := column(t, s.db, q)
			slices.Sort(got)
			slices.Sort(want[name])
			if !slices.Equal(got, want[name]) {
				t.Errorf("%s:\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(want[name], "\n"))
			}
		}
		if bad := column(t, s.db, `SELECT "table" FROM pragma_foreign_key_check`); len(bad) != 0 {
			t.Errorf("dangling references in %v", bad)
		}
		services, err := s.ListServices()
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, svc := range services {
			names = append(names, svc.Name)
		}
		if want := []string{"bench", "immich", "rf-drill-l4-4567cdef-app", "rf-drill-l4-4567cdef-mixed", "rf-drill-l4-4567cdef-worker", "rf-drill-notes"}; !slices.Equal(names, want) {
			t.Errorf("services = %v; want %v", names, want)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
