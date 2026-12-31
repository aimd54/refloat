// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package closure

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBuildFindingKinds(t *testing.T) {
	dump := []Source{{Label: "database dump", Path: "/srv/dumps/app.sql", Dump: true}}
	cases := []struct {
		name         string
		in           Input
		wantKind     string
		wantSeverity Severity
		wantSubject  string
		wantDetail   string // substring of Detail
		wantFix      string // substring of Fix
	}{
		{
			name:     "secret",
			in:       Input{Secrets: []Secret{{Container: "app", Var: "DB_PASSWORD"}}},
			wantKind: KindSecretRequired, wantSeverity: SeverityGap, wantSubject: "app DB_PASSWORD",
			wantDetail: "no backup contains it", wantFix: "password manager",
		},
		{
			name:     "secret in a command",
			in:       Input{Secrets: []Secret{{Container: "cache", Var: "(cmd)"}}},
			wantKind: KindSecretRequired, wantSeverity: SeverityGap, wantSubject: "cache (cmd)",
			wantDetail: "cache needs the secret in its command,", wantFix: "Keep the secret in its command for cache",
		},
		{
			name: "outside mount",
			in: Input{Outside: []Outside{{Name: "edge/caddy", Reason: "publishes port 443 on network proxy, which web uses", NeededBy: "web",
				Unbacked: []Mount{{Container: "edge/caddy", Dest: "/etc/caddy", Source: "/srv/caddy"}}}}},
			wantKind: KindOutsideMount, wantSeverity: SeverityGap, wantSubject: "edge/caddy /etc/caddy",
			wantDetail: "web appears to depend on edge/caddy, which this rehearsal did not start. " +
				"Its mount /etc/caddy (host path /srv/caddy) is in no recent snapshot of the repositories you gave.",
			wantFix: "Add /srv/caddy to a backup, or plan how the new box gets its own edge/caddy.",
		},
		{
			name: "outside mount the user named",
			in: Input{Outside: []Outside{{Name: "tunnel", Reason: "named with --needs",
				Unbacked: []Mount{{Container: "tunnel", Dest: "/etc/tunnel", Source: "/srv/tunnel"}}}}},
			wantKind: KindOutsideMount, wantSeverity: SeverityGap, wantSubject: "tunnel /etc/tunnel",
			wantDetail: "You named tunnel as needed, and this rehearsal did not start it.", wantFix: "Add /srv/tunnel",
		},
		{
			name: "outside database data dir is a gap, not a blocker",
			in: Input{Outside: []Outside{{Name: "data/postgres", NeededBy: "web",
				Unbacked: []Mount{{Container: "data/postgres", Dest: "/var/lib/postgresql/data", Source: "/srv/pg"}}}}},
			wantKind: KindOutsideMount, wantSeverity: SeverityGap, wantSubject: "data/postgres /var/lib/postgresql/data",
			wantDetail: "Refloat did not look for a dump of that database.", wantFix: "Schedule a pg_dump of data/postgres",
		},
		{
			name: "uncertain outside container",
			in: Input{Outside: []Outside{{Name: "edge/nginx", NeededBy: "web", Uncertain: true,
				Reason: "runs on the host network and may be the proxy in front of web"}}},
			wantKind: KindOutsideUncertain, wantSeverity: SeverityInfo, wantSubject: "edge/nginx",
			wantDetail: "edge/nginx runs on the host network and may be the proxy in front of web. This rehearsal did not check it.",
			wantFix:    "If web needs it, run again with --needs edge/nginx.",
		},
		{
			name:     "unbacked config dir",
			in:       Input{Unmapped: []Mount{{Container: "proxy", Dest: "/etc/caddy", Source: "/srv/caddy"}}},
			wantKind: KindUnbackedMount, wantSeverity: SeverityGap, wantSubject: "proxy /etc/caddy",
			wantDetail: "host path /srv/caddy", wantFix: "Add /srv/caddy to a backup",
		},
		{
			name: "unbacked postgres data dir without dump",
			in: Input{Unmapped: []Mount{{Container: "db", Dest: "/var/lib/postgresql/data",
				Source: "/var/lib/docker/volumes/pg/_data"}}},
			wantKind: KindUnbackedMount, wantSeverity: SeverityBlocker, wantSubject: "db /var/lib/postgresql/data",
			wantDetail: "empty database", wantFix: "pg_dump",
		},
		{
			name: "unbacked postgres data dir with dump",
			in: Input{Sources: dump, Unmapped: []Mount{{Container: "db", Dest: "/var/lib/postgresql/data",
				Source: "/var/lib/docker/volumes/pg/_data"}}},
			wantKind: KindUnbackedMount, wantSeverity: SeverityInfo, wantSubject: "db /var/lib/postgresql/data",
			wantDetail: "rebuilt it from the database dump", wantFix: "Nothing to do",
		},
		{
			name:     "unbacked postgres data dir in another place",
			in:       Input{Unmapped: []Mount{{Container: "db", Dest: "/data", Source: "/srv/pg", Content: ContentPostgres}}},
			wantKind: KindUnbackedMount, wantSeverity: SeverityBlocker, wantSubject: "db /data",
			wantDetail: "empty database", wantFix: "pg_dump",
		},
		{
			name:     "unbacked mysql data dir in another place",
			in:       Input{Unmapped: []Mount{{Container: "db", Dest: "/data", Source: "/srv/my", Content: ContentMySQL}}},
			wantKind: KindUnbackedMount, wantSeverity: SeverityBlocker, wantSubject: "db /data",
			wantDetail: "empty database", wantFix: "mysqldump",
		},
		{
			name: "usual postgres volume of a server with its data elsewhere",
			in: Input{Unmapped: []Mount{{Container: "db", Dest: "/var/lib/postgresql/data", Source: "/srv/own",
				Content: ContentNoDatabase}}},
			wantKind: KindUnbackedMount, wantSeverity: SeverityGap, wantSubject: "db /var/lib/postgresql/data",
			wantDetail: "started it from the image defaults", wantFix: "holds nothing you need",
		},
		{
			name:     "unbacked mariadb data dir without dump",
			in:       Input{Unmapped: []Mount{{Container: "db", Dest: "/var/lib/mysql", Source: "/srv/mysql"}}},
			wantKind: KindUnbackedMount, wantSeverity: SeverityBlocker, wantSubject: "db /var/lib/mysql",
			wantDetail: "empty database", wantFix: "mariadb-dump or mysqldump",
		},
		{
			name: "unbacked mariadb data dir with dump",
			in: Input{Sources: []Source{{Label: "database dump", Dump: true, Container: "db"}},
				Unmapped: []Mount{{Container: "db", Dest: "/var/lib/mysql", Source: "/srv/mysql"}}},
			wantKind: KindUnbackedMount, wantSeverity: SeverityInfo, wantSubject: "db /var/lib/mysql",
			wantDetail: "rebuilt it from the database dump", wantFix: "Nothing to do",
		},
		{
			name: "dump loaded into another server",
			in: Input{Sources: []Source{{Label: "database dump", Dump: true, Container: "pg"}},
				Unmapped: []Mount{{Container: "db", Dest: "/var/lib/mysql", Source: "/srv/mysql"}}},
			wantKind: KindUnbackedMount, wantSeverity: SeverityBlocker, wantSubject: "db /var/lib/mysql",
			wantDetail: "empty database", wantFix: "mariadb-dump or mysqldump",
		},
		{
			name:     "file mount",
			in:       Input{FileMounts: []Mount{{Container: "proxy", Dest: "/etc/caddy/Caddyfile", Source: "/srv/caddy/Caddyfile"}}},
			wantKind: KindFileMount, wantSeverity: SeverityGap, wantSubject: "proxy /etc/caddy/Caddyfile",
			wantDetail: "single file", wantFix: "copy /srv/caddy/Caddyfile out of your backup by hand",
		},
		{
			name:     "unpinned image",
			in:       Input{UnpinnedImages: []Image{{Container: "web", Ref: "nginx:latest"}}},
			wantKind: KindUnpinnedImage, wantSeverity: SeverityGap, wantSubject: "web",
			wantDetail: "nginx:latest", wantFix: "digest",
		},
		{
			name:     "live data dir",
			in:       Input{LiveDataDirs: []DataDir{{Container: "db", DumpTool: "pg_dump"}}},
			wantKind: KindLiveDataDir, wantSeverity: SeverityGap, wantSubject: "db",
			wantDetail: "no database dump exists", wantFix: "pg_dump of db",
		},
		{
			name:     "db auth relaxed",
			in:       Input{AuthRelaxed: []string{"db"}},
			wantKind: KindDBAuthNotVerified, wantSeverity: SeverityInfo, wantSubject: "db",
			wantDetail: "placeholder password", wantFix: "password manager",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Build(c.in)
			if len(r.Findings) != 1 {
				t.Fatalf("findings = %+v; want exactly one", r.Findings)
			}
			f := r.Findings[0]
			if f.Kind != c.wantKind || f.Severity != c.wantSeverity || f.Subject != c.wantSubject {
				t.Errorf("finding = %s/%s/%q; want %s/%s/%q", f.Kind, f.Severity, f.Subject, c.wantKind, c.wantSeverity, c.wantSubject)
			}
			if !strings.Contains(f.Detail, c.wantDetail) {
				t.Errorf("detail %q does not contain %q", f.Detail, c.wantDetail)
			}
			if !strings.Contains(f.Fix, c.wantFix) {
				t.Errorf("fix %q does not contain %q", f.Fix, c.wantFix)
			}
		})
	}
}

func TestBuildSkipsHostSystemPaths(t *testing.T) {
	r := Build(Input{Unmapped: []Mount{
		{Container: "app", Dest: "/etc/localtime", Source: "/etc/localtime"},
		{Container: "watchtower", Dest: "/var/run/docker.sock", Source: "/var/run/docker.sock"},
		{Container: "agent", Dest: "/host/proc", Source: "/proc"},
		{Container: "agent", Dest: "/host/sys", Source: "/sys/fs/cgroup"},
	}})
	if len(r.Findings) != 0 {
		t.Errorf("host system paths reported: %+v", r.Findings)
	}
}

func TestBuildOrdersBySeverityThenSubject(t *testing.T) {
	r := Build(Input{
		Secrets:     []Secret{{Container: "web", Var: "TOKEN"}, {Container: "app", Var: "DB_PASSWORD"}},
		AuthRelaxed: []string{"db"},
		Unmapped:    []Mount{{Container: "db", Dest: "/var/lib/postgresql/data", Source: "/srv/pg"}},
	})
	var got []string
	for _, f := range r.Findings {
		got = append(got, string(f.Severity)+":"+f.Subject)
	}
	want := []string{"blocker:db /var/lib/postgresql/data", "gap:app DB_PASSWORD", "gap:web TOKEN", "info:db"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("order = %v; want %v", got, want)
	}
	if r.Count(SeverityBlocker) != 1 || r.Count(SeverityGap) != 2 || r.Count(SeverityInfo) != 1 {
		t.Errorf("counts = %d/%d/%d; want 1/2/1", r.Count(SeverityBlocker), r.Count(SeverityGap), r.Count(SeverityInfo))
	}
}

func TestReportJSONShape(t *testing.T) {
	raw, err := json.Marshal(Build(Input{Service: "demo"}))
	if err != nil {
		t.Fatal(err)
	}
	// No findings marshals as [] (not null) and an unknown recovery
	// point is omitted rather than printed as year 1.
	if want := `{"service":"demo","skew_ns":0,"findings":[]}`; string(raw) != want {
		t.Errorf("json = %s; want %s", raw, want)
	}
}

func withTime(s Source, at time.Time) Source {
	s.Time = at
	return s
}

func TestBuildRecoveryPointAndSkew(t *testing.T) {
	day := 24 * time.Hour
	t0 := time.Date(2026, 9, 12, 3, 0, 0, 0, time.UTC)
	media := Source{Label: "immich-server data at /usr/src/app/upload", Path: "/srv/immich/library", SnapshotID: "aaaa", Time: t0}
	dump := Source{Label: "database dump", Path: "/srv/immich/backups/immich.sql.gz", SnapshotID: "bbbb", Time: t0.Add(9 * day), Dump: true}

	cases := []struct {
		name            string
		in              Input
		wantRP          time.Time
		wantSkew        time.Duration
		wantSkewFinding bool
	}{
		{"no sources", Input{}, time.Time{}, 0, false},
		{"one source", Input{Sources: []Source{media}}, t0, 0, false},
		{"sources without a time are ignored", Input{Sources: []Source{media, {Label: "unknown"}}}, t0, 0, false},
		{"nine days apart", Input{Sources: []Source{dump, media}}, t0, 9 * day, true},
		{"within the default 24h", Input{Sources: []Source{media, withTime(dump, t0.Add(23*time.Hour))}}, t0, 23 * time.Hour, false},
		{"custom max skew", Input{MaxSkew: time.Hour, Sources: []Source{media, withTime(dump, t0.Add(2*time.Hour))}}, t0, 2 * time.Hour, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Build(c.in)
			if !r.RecoveryPoint.Equal(c.wantRP) {
				t.Errorf("recovery point = %s; want %s", r.RecoveryPoint, c.wantRP)
			}
			if r.Skew != c.wantSkew {
				t.Errorf("skew = %s; want %s", r.Skew, c.wantSkew)
			}
			got := r.Count(SeverityGap) == 1 && r.Findings[0].Kind == KindRecoveryPointSkew
			if got != c.wantSkewFinding {
				t.Errorf("skew finding = %v; want %v (%+v)", got, c.wantSkewFinding, r.Findings)
			}
		})
	}

	r := Build(Input{Sources: []Source{dump, media}})
	want := "The immich-server data at /usr/src/app/upload is 9 days older than the database dump: " +
		"a restore pairs data from 2026-09-12 with data from 2026-09-21."
	if r.Findings[0].Detail != want {
		t.Errorf("detail = %q; want %q", r.Findings[0].Detail, want)
	}
	if r.Findings[0].Subject != media.Label {
		t.Errorf("subject = %q; want the oldest source %q", r.Findings[0].Subject, media.Label)
	}
}

func TestHumanDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		30 * time.Second:             "less than a minute",
		time.Minute:                  "1 minute",
		90 * time.Minute:             "90 minutes",
		2 * time.Hour:                "2 hours",
		47 * time.Hour:               "47 hours",
		48 * time.Hour:               "2 days",
		9*24*time.Hour + 5*time.Hour: "9 days",
	} {
		if got := humanDuration(d); got != want {
			t.Errorf("humanDuration(%s) = %q; want %q", d, got, want)
		}
	}
}

func TestReportText(t *testing.T) {
	t0 := time.Date(2026, 9, 12, 3, 0, 0, 0, time.UTC)
	r := Build(Input{
		Service: "immich",
		Secrets: []Secret{{Container: "immich-server", Var: "DB_PASSWORD"}},
		Unmapped: []Mount{
			{Container: "database", Dest: "/var/lib/postgresql/data", Source: "/srv/immich/postgres"},
			{Container: "immich-server", Dest: "/etc/localtime", Source: "/etc/localtime"},
		},
		AuthRelaxed: []string{"database"},
		Sources: []Source{
			{Label: "immich-server data at /usr/src/app/upload", Path: "/srv/immich/library", Time: t0},
			{Label: "database dump", Path: "/srv/immich/library/backups/immich.sql.gz", Time: t0.Add(9 * 24 * time.Hour), Dump: true},
		},
	})
	want := `Recovery closure report for immich
Recovery point: 2026-09-12 03:00 UTC, the oldest backup this restore used.
The backups it combines span 9 days.
0 blockers, 2 gaps, 2 notes.

Gaps: close these before you rely on this restore.
  - immich-server needs DB_PASSWORD, and no backup contains it: the drill ran with a placeholder.
    Fix: Keep DB_PASSWORD for immich-server in your password manager; a real restore must set it again.
  - The immich-server data at /usr/src/app/upload is 9 days older than the database dump: a restore pairs data from 2026-09-12 with data from 2026-09-21.
    Fix: Back up this service in one job (dump the database first, then snapshot every path in the same backup run) so all of its data shares one recovery point.

Notes: worth knowing, no backup change needed.
  - The drill opened database to the placeholder password it gave your apps, because no backup holds the real ones. Whether your apps' saved database passwords still match was not tested.
    Fix: Keep the database passwords in your password manager and set them exactly as before on the new box.
  - database keeps its database in /var/lib/postgresql/data (host path /srv/immich/postgres), which is in no backup; the drill rebuilt it from the database dump instead.
    Fix: Nothing to do while the dump job keeps running: restoring from a dump is the reliable way.
`
	if got := r.Text(); got != want {
		t.Errorf("Text() mismatch\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestReportTextEmpty(t *testing.T) {
	want := `Recovery closure report for demo
Recovery point: unknown, no backup snapshot was resolved.
No closure findings.
`
	if got := Build(Input{Service: "demo"}).Text(); got != want {
		t.Errorf("Text() = %q; want %q", got, want)
	}
}
