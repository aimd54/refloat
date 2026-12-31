// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"slices"
	"testing"

	"github.com/aimd54/refloat/internal/closure"
)

func TestPGDataDir(t *testing.T) {
	for _, c := range []struct {
		cmd  []string
		want string
	}{
		{nil, "/data/pg"},
		{[]string{"postgres", "-c", "shared_buffers=1GB"}, "/data/pg"},
		{[]string{"postgres", "-D", "/srv/pg/"}, "/srv/pg"},
		{[]string{"-D/srv/pg"}, "/srv/pg"},
		{[]string{"postgres", "-c", "data_directory=/srv/pg"}, "/srv/pg"},
		{[]string{"-cdata_directory=/srv/pg"}, "/srv/pg"},
		{[]string{"--data_directory=/srv/pg"}, "/srv/pg"},
		{[]string{"--data-directory=/srv/pg"}, "/srv/pg"},
		{[]string{"-D", "/first", "-D", "/srv/pg"}, "/srv/pg"},
		{[]string{"postgres", "-D"}, "/data/pg"},
	} {
		if got := (l4Container{PGData: "/data/pg", Cmd: c.cmd}).pgDataDir(); got != c.want {
			t.Errorf("pgDataDir() with %q = %q; want %q", c.cmd, got, c.want)
		}
	}
}

// TestRestoredDataDir: the mount closest to the data directory decides.
func TestRestoredDataDir(t *testing.T) {
	const legacy, parent = "/var/lib/postgresql/data", "/var/lib/postgresql"
	for _, c := range []struct {
		name, pgdata       string
		restored, unmapped []string
		want               bool
		database           string // the unmapped mount that holds the database
	}{
		{"usual directory", legacy, []string{legacy}, nil, true, ""},
		{"versioned directory", parent + "/18/docker", []string{parent}, nil, true, ""},
		{"moved directory", "/data/pg", []string{"/data"}, []string{legacy}, true, ""},
		{"moved directory without a backup", "/data/pg", []string{"/conf"}, []string{"/data", legacy}, false, "/data"},
		{"only the volume the server leaves empty", "/data/pg", []string{legacy}, []string{"/data"}, false, "/data"},
		{"image volume over a restored parent", legacy, []string{parent}, []string{legacy}, false, legacy},
		{"unknown directory", "", []string{legacy}, nil, true, ""},
	} {
		ct := l4Container{Name: "db", Image: "postgres:18", PGData: c.pgdata}
		plan := &l4Plan{Volumes: []*l4Volume{{Name: "v"}}, mounts: map[string]map[string]string{"db": {}}}
		for _, dest := range c.restored {
			ct.Mounts = append(ct.Mounts, l4Mount{Dest: dest})
			plan.mounts["db"][dest] = "v"
		}
		for _, dest := range c.unmapped {
			ct.Mounts = append(ct.Mounts, l4Mount{Dest: dest})
			plan.unmapped = append(plan.unmapped, closure.Mount{Container: "db", Dest: dest})
		}
		plan.Containers = []l4Container{ct}
		if got := plan.restoredDataDir(ct); got != c.want {
			t.Errorf("%s: restoredDataDir = %v; want %v", c.name, got, c.want)
		}
		for _, m := range plan.unmappedMounts() {
			want := closure.ContentNoDatabase
			if m.Dest == c.database {
				want = closure.ContentPostgres
			}
			if m.Content != want {
				t.Errorf("%s: content of %s = %d; want %d", c.name, m.Dest, m.Content, want)
			}
		}
		if len(c.unmapped) != len(plan.unmappedMounts()) || slices.ContainsFunc(plan.unmapped, func(m closure.Mount) bool { return m.Content != 0 }) {
			t.Errorf("%s: unmappedMounts changed the plan", c.name)
		}
	}
}
