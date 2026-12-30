// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package demo

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/runbook"
	"github.com/aimd54/refloat/internal/store"
)

// Lab is the simulated lab: its engine, its repositories and its drills,
// all anchored at the moment the demo started.
type Lab struct {
	Start  time.Time
	Docker *Docker
	Restic *Restic
	Drills *Drills
}

// New builds a lab whose history ends at start.
func New(start time.Time) *Lab {
	return &Lab{Start: start, Docker: NewDocker(), Restic: NewRestic(start), Drills: &Drills{}}
}

// Deps are the real components the seed drives.
type Deps struct {
	Store   *store.Store
	Mapper  *mapping.Mapper
	Engine  *drill.Engine
	Runbook *runbook.Generator
	// DockerCol and ResticCol must be the collectors built over the lab's
	// Docker and Restic.
	DockerCol collect.Collector
	ResticCol collect.Collector
}

// DemoUser is the account every demo request acts as.
const DemoUser = "demo"

const day = 24 * time.Hour

// Seed writes three weeks of history into an empty store: collection
// cycles with drift, services and their backup mappings, drills and
// their runs, runbook exports and notifications. It leaves the lab in
// its present state, ready for the real collectors and scheduler.
func (l *Lab) Seed(ctx context.Context, d Deps) error {
	s := seeder{Lab: l, Deps: d}
	steps := []func(context.Context) error{
		s.settings,
		s.cycle(0, 21*day, true),
		s.inventory,
		s.cycle(1, 9*day, false),
		s.export(8 * day),
		s.cycle(2, 3*day, false),
		s.cycle(3, 5*time.Hour, false),
		s.services,
		s.drills,
		s.export(2 * time.Hour),
		s.notifications,
	}
	for _, step := range steps {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

type seeder struct {
	*Lab
	Deps
}

func (s seeder) at(ago time.Duration) string { return store.FormatTime(s.Start.Add(-ago)) }

func (s seeder) exec(q string, args ...any) error {
	_, err := s.Store.DB().Exec(q, args...)
	return err
}

// backdate moves everything written since `since` to the time `to`, so a
// collection cycle run now reads as one that ran in the past.
func (s seeder) backdate(since, to string) error {
	cols := []struct{ table, col string }{
		{"graph_changes", "cycle_ts"}, {"graph_changes", "created_at"},
		{"entities", "first_seen"}, {"entities", "last_seen"}, {"entities", "deleted_at"},
		{"edges", "first_seen"}, {"edges", "last_seen"}, {"edges", "deleted_at"},
		{"services", "created_at"}, {"mappings", "created_at"}, {"mappings", "decided_at"},
		{"graph_snapshots", "created_at"}, {"observations", "ts"},
	}
	for _, c := range cols {
		q := fmt.Sprintf("UPDATE %s SET %s = ? WHERE %s >= ?", c.table, c.col, c.col)
		if err := s.exec(q, to, since); err != nil {
			return fmt.Errorf("backdate %s.%s: %w", c.table, c.col, err)
		}
	}
	return nil
}

func (s seeder) settings(context.Context) error {
	if _, err := s.Store.CreateUser(DemoUser, "demo-mode-has-no-password"); err != nil {
		return err
	}
	// Local backups with restic, offsite with kopia: Refloat reads both.
	for _, r := range []struct{ kind, uri string }{{"restic", LocalRepo}, {"kopia", OffsiteRepo}} {
		if _, err := s.Store.CreateBackupRepo(r.kind, r.uri, nil); err != nil {
			return err
		}
	}
	values := map[string]any{
		"runbook.lab": map[string]string{"name": "Demo lab"},
		"emergency.facts": map[string]string{
			"system_overview":           "One server, lab-host, runs every service in Docker. Backups go to a local disk nightly and offsite weekly.",
			"password_manager_location": "The vault service itself; a printed recovery kit sits in the fire safe.",
			"direct_access_steps":       "Boot lab-host from the recovery stick, mount /mnt/backup, and run restic with the key from the recovery kit.",
			"contacts":                  "The lab's owner; the ISP's support line for the uplink.",
		},
		// New snapshots appear every few minutes in the demo, so measured
		// RPO visibly moves.
		"collector.restic": map[string]int{"interval_minutes": 15},
	}
	for k, v := range values {
		if err := s.Store.PutSetting(k, v); err != nil {
			return err
		}
	}
	return nil
}

// cycle runs the Docker collector over phase p, refreshes the services
// and mappings, and backdates it all to `ago`. The very first cycle is
// the initial inventory, so its "appeared" changes are not kept.
func (s seeder) cycle(p int, ago time.Duration, first bool) func(context.Context) error {
	return func(ctx context.Context) error {
		s.Docker.SetPhase(p)
		since := store.Now()
		if _, err := s.DockerCol.Run(ctx); err != nil {
			return fmt.Errorf("docker cycle %d: %w", p, err)
		}
		if !first {
			if err := s.Mapper.Refresh(ctx); err != nil {
				return err
			}
		}
		if first {
			if err := s.exec("DELETE FROM graph_changes WHERE created_at >= ?", since); err != nil {
				return err
			}
		}
		return s.backdate(since, s.at(ago))
	}
}

// inventory adds the repositories' snapshots to the first cycle and
// derives the services and mappings from it.
func (s seeder) inventory(ctx context.Context) error {
	since := store.Now()
	if _, err := s.ResticCol.Run(ctx); err != nil {
		return fmt.Errorf("restic inventory: %w", err)
	}
	if err := s.Mapper.Refresh(ctx); err != nil {
		return err
	}
	if err := s.exec("DELETE FROM graph_changes WHERE created_at >= ?", since); err != nil {
		return err
	}
	return s.backdate(since, s.at(21*day))
}

var serviceFacts = map[string]struct{ display, tier, notes string }{
	"photos":          {"Photos", "gold", "Family photo library. Irreplaceable: two backups, one offsite."},
	"paperwork":       {"Documents", "gold", "Scanned paperwork with full-text search."},
	"vault":           {"Password vault", "gold", "Holds the credentials every other recovery needs."},
	"home-automation": {"Home automation", "silver", ""},
	"media-server":    {"Media server", "bronze", "The media itself is re-downloadable; only the config matters."},
	"reverse-proxy":   {"Reverse proxy", "silver", "Config is in git; certificates re-issue on start."},
}

func (s seeder) services(context.Context) error {
	svcs, err := s.Store.ListServices()
	if err != nil {
		return err
	}
	for _, svc := range svcs {
		if f, ok := serviceFacts[svc.Name]; ok {
			if err := s.Store.UpdateService(svc.ID, f.display, f.tier, f.notes); err != nil {
				return err
			}
		}
	}
	return nil
}

// A past run: how long ago it started and how long the restore took.
type pastRun struct {
	ago time.Duration
	rto time.Duration
}

var drillHistory = []struct {
	service string
	level   int
	runs    []pastRun
}{
	{"photos", 1, []pastRun{{20 * day, 52 * time.Second}, {13 * day, 61 * time.Second}, {6 * day, 48 * time.Second}, {1 * day, 55 * time.Second}}},
	{"photos", 2, []pastRun{{18 * day, 3*time.Minute + 10*time.Second}, {11 * day, 2*time.Minute + 47*time.Second}, {4 * day, 3*time.Minute + 2*time.Second}}},
	{"photos", 3, []pastRun{{16 * day, 6*time.Minute + 30*time.Second}, {2 * day, 5*time.Minute + 55*time.Second}}},
	{"paperwork", 1, []pastRun{{19 * day, 41 * time.Second}, {12 * day, 39 * time.Second}, {5 * day, 44 * time.Second}}},
	{"paperwork", 3, []pastRun{{15 * day, 7*time.Minute + 12*time.Second}, {8 * day, 4*time.Minute + 40*time.Second}, {1*day + 3*time.Hour, 4*time.Minute + 51*time.Second}}},
	{"vault", 1, []pastRun{{26 * day, 22 * time.Second}, {19 * day, 25 * time.Second}}},
	{"vault", 2, []pastRun{{24 * day, 58 * time.Second}}},
}

func (s seeder) drills(context.Context) error {
	byName := map[string]string{}
	svcs, err := s.Store.ListServices()
	if err != nil {
		return err
	}
	for _, svc := range svcs {
		byName[svc.Name] = svc.ID
	}
	// The documents restore worked until its backups stalled.
	s.Drills.setHealthy(true)
	defer s.Drills.setHealthy(false)

	for _, h := range drillHistory {
		svcID, ok := byName[h.service]
		if !ok {
			return fmt.Errorf("demo service %s missing", h.service)
		}
		dr, err := s.Store.CreateDrill(svcID, h.level, drill.DefaultSchedule(h.level), nil, "", "", "")
		if err != nil {
			return err
		}
		if err := s.exec("UPDATE drills SET created_at = ? WHERE id = ?", s.at(27*day), dr.ID); err != nil {
			return err
		}
		for _, r := range h.runs {
			if h.service == "paperwork" && h.level == 3 && r.ago < 10*day {
				s.Drills.setHealthy(false)
			}
			s.Engine.RunAndWait(dr.ID)
			runs, err := s.Store.ListDrillRuns(store.DrillRunFilter{DrillID: dr.ID, Limit: 1})
			if err != nil || len(runs) == 0 {
				return fmt.Errorf("demo drill run missing: %v", err)
			}
			run := runs[0]
			summary := run.Summary
			if run.Status == "passed" {
				summary = fmt.Sprintf("L%d passed in %s", h.level, r.rto)
			}
			started := s.Start.Add(-r.ago)
			if err := s.exec("UPDATE drill_runs SET started_at = ?, finished_at = ?, rto_ms = ?, summary = ? WHERE id = ?",
				store.FormatTime(started), store.FormatTime(started.Add(r.rto)), r.rto.Milliseconds(), summary, run.ID); err != nil {
				return err
			}
		}
		s.Drills.setHealthy(true)
	}
	return nil
}

func (s seeder) export(ago time.Duration) func(context.Context) error {
	return func(context.Context) error {
		exp, err := s.Runbook.Export(s.Start.Add(-ago))
		if err != nil {
			return fmt.Errorf("runbook export: %w", err)
		}
		return s.exec("UPDATE runbook_exports SET created_at = ? WHERE id = ?", s.at(ago), exp.ID)
	}
}

func (s seeder) notifications(context.Context) error {
	notes := []struct {
		ago         time.Duration
		kind, title string
		body        string
	}{
		{14 * day, "weekly_digest", "Weekly digest: 6 services, 2 at risk", "Drills: 9 passed, 0 failed this week."},
		{8 * day, "drill_failed", "Drill failed: paperwork L3", "Failure: probe_failure"},
		{7 * day, "weekly_digest", "Weekly digest: 6 services, 2 at risk", "Drills: 7 passed, 1 failed this week."},
		{3 * day, "rpo_breach", "RPO breach: 1 service", "paperwork: newest backup is 3d old (policy 1d)"},
		{1*day + 3*time.Hour, "drill_failed", "Drill failed: paperwork L3", "Failure: probe_failure"},
	}
	for _, n := range notes {
		payload, _ := json.Marshal(map[string]any{"title": n.title, "body": n.body})
		if err := s.Store.LogNotification(n.kind, payload, true, ""); err != nil {
			return err
		}
		if err := s.exec("UPDATE notifications_log SET ts = ? WHERE id = (SELECT MAX(id) FROM notifications_log)", s.at(n.ago)); err != nil {
			return err
		}
	}
	return nil
}
