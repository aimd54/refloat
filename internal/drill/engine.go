// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/probe"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// Publisher is the SSE fan-out (satisfied by *server.Bus).
type Publisher interface {
	Publish(eventType string, data any)
}

// Notifier receives drill outcomes (wired to ntfy in M9; nil is fine).
type Notifier interface {
	DrillFinished(run store.DrillRun, drill store.Drill, service store.Service)
}

type Engine struct {
	st       *store.Store
	g        *graph.Service
	box      *secret.Box
	bus      Publisher
	log      *slog.Logger
	dataDir  string
	notifier Notifier
	probes   *probe.Library
	outside  []closure.Outside
	sim      Simulator
	tools    *tools.Opener
	lists    Refresher
	progress func(step, detail, errText string)

	// localCertDir holds the TLS files of the default runner; "" = no TLS.
	localCertDir string

	// serverErrorGrace is how long a generic L4 check lets an app answer
	// with server errors before it fails.
	serverErrorGrace time.Duration

	// readyTimeout bounds the wait for one L4 container without a probe
	// spec timeout; 0 = l4ReadyTimeout.
	readyTimeout time.Duration

	// listTimeout bounds the reading of one repository's snapshot list.
	listTimeout time.Duration

	// settle is how long an L4 stack must stay up after its checks.
	settle time.Duration

	// sem enforces the design's concurrency budget: one drill at a time.
	sem chan struct{}

	// created separates this process's runs from those a previous one left.
	created string

	mu      sync.Mutex
	cron    *cron.Cron
	entries map[string]cron.EntryID // drill id → cron entry
	running map[string]bool
}

func NewEngine(st *store.Store, g *graph.Service, box *secret.Box, bus Publisher, dataDir string, log *slog.Logger) *Engine {
	return &Engine{
		st: st, g: g, box: box, bus: bus, log: log, dataDir: dataDir, tools: tools.New(st, dataDir),
		sem: make(chan struct{}, 1),

		serverErrorGrace: time.Minute,
		listTimeout:      defaultListTimeout,
		settle:           l4Settle,
		created:          store.Now(),

		entries: map[string]cron.EntryID{},
		running: map[string]bool{},
	}
}

// Simulator stands in for the drill levels: it reports its steps through
// step and returns the outcome (a *Failure, built with Fail, to name the
// kind). Everything around the levels (runs, evidence, events,
// notifications) stays real. Only the demo mode sets one.
type Simulator func(ctx context.Context, level int, service string, step func(name, detail string)) error

// SetTools shares the backup tool opener with the collector. Drills list
// snapshots with it; what they check and restore, they read with an opener
// of their own (runContext.tools).
func (e *Engine) SetTools(o *tools.Opener) { e.tools = o }

// SetRefresher makes L2, L3 and L4 read the snapshot lists of their
// repositories again before they choose a snapshot.
func (e *Engine) SetRefresher(r Refresher) { e.lists = r }

// SetSimulator replaces the drill levels with s.
func (e *Engine) SetSimulator(s Simulator) { e.sim = s }

// SetNotifier attaches an outcome notifier (M9).
func (e *Engine) SetNotifier(n Notifier) { e.notifier = n }

// SetProbes attaches the probe library used by L3 spec checks and, at
// L4 in v0.2, restore order and readiness.
func (e *Engine) SetProbes(lib *probe.Library) { e.probes = lib }

// SetOutside adds containers outside the service, which it needs, to the
// closure report of every L4 run.
func (e *Engine) SetOutside(outside []closure.Outside) { e.outside = outside }

// SetLocalCertDir makes the default runner connect over TLS with the
// ca.pem, cert.pem and key.pem in dir. Its host must be tcp://. Named
// runner profiles and the orphan cleanup of Start are not affected.
func (e *Engine) SetLocalCertDir(dir string) { e.localCertDir = dir }

// SetProgress streams every evidence step as it is recorded, already
// scrubbed of secrets (refloat rehearse prints them). nil = silent.
func (e *Engine) SetProgress(fn func(step, detail, errText string)) { e.progress = fn }

// ValidateSchedule checks a cron expression before it is stored.
func ValidateSchedule(expr string) error {
	_, err := cron.ParseStandard(expr)
	return err
}

// Start clears up the runs a previous process left unfinished,
// garbage-collects drill orphans, loads schedules, and runs the cron loop
// until ctx is done.
func (e *Engine) Start(ctx context.Context) {
	if err := e.closeInterrupted(ctx); err != nil {
		e.log.Warn("interrupted drill runs not closed", "err", err)
	}
	if err := e.removeLeftScratch(); err != nil {
		e.log.Warn("scratch of interrupted drills not removed", "err", err)
	}
	if err := e.gcOrphans(ctx); err != nil {
		e.log.Warn("drill orphan GC failed (drill runner unavailable?)", "err", err)
	}
	e.mu.Lock()
	e.cron = cron.New()
	e.mu.Unlock()
	if err := e.Reload(); err != nil {
		e.log.Error("load drill schedules", "err", err)
	}
	e.cron.Start()
	<-ctx.Done()
	stopCtx := e.cron.Stop()
	<-stopCtx.Done()
}

// Reload re-syncs cron entries with the drills table; call after any
// drill CRUD.
func (e *Engine) Reload() error {
	drills, err := e.st.ListDrills()
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cron == nil {
		return nil // not started yet
	}
	for _, id := range e.entries {
		e.cron.Remove(id)
	}
	e.entries = map[string]cron.EntryID{}
	for _, d := range drills {
		if !d.Enabled {
			continue
		}
		drill := d
		entryID, err := e.cron.AddFunc(d.Schedule, func() { e.fire(drill.ID, "cron") })
		if err != nil {
			e.log.Error("invalid drill schedule", "drill", d.ID, "schedule", d.Schedule, "err", err)
			continue
		}
		e.entries[d.ID] = entryID
	}
	return nil
}

// RunNow triggers a drill immediately (manual runs bypass the window).
func (e *Engine) RunNow(drillID string) error {
	d, err := e.st.DrillByID(drillID)
	if err != nil {
		return err
	}
	if d == nil {
		return fmt.Errorf("drill not found")
	}
	go e.fire(drillID, "manual")
	return nil
}

// RunAndWait runs a drill now and returns once it has finished.
func (e *Engine) RunAndWait(drillID string) { e.fire(drillID, "manual") }

func (e *Engine) fire(drillID, trigger string) {
	e.mu.Lock()
	if e.running[drillID] {
		e.mu.Unlock()
		return
	}
	e.running[drillID] = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.running, drillID)
		e.mu.Unlock()
	}()

	d, err := e.st.DrillByID(drillID)
	if err != nil || d == nil {
		return
	}
	if trigger == "cron" && !inWindow(time.Now(), d.WindowStart, d.WindowEnd) {
		e.log.Info("drill outside allowed window; skipping", "drill", d.ID)
		return
	}

	e.sem <- struct{}{} // concurrency 1
	defer func() { <-e.sem }()

	// Re-check the window: waiting on the semaphore may have crossed it.
	if trigger == "cron" && !inWindow(time.Now(), d.WindowStart, d.WindowEnd) {
		e.log.Info("window closed while queued; skipping", "drill", d.ID)
		return
	}
	e.execute(*d, trigger)
}

func (e *Engine) execute(d store.Drill, trigger string) {
	e.executeCtx(context.Background(), d, trigger)
}

// executeCtx is execute under a caller's context: cancelling parent
// aborts the drill like an exhausted budget would.
func (e *Engine) executeCtx(parent context.Context, d store.Drill, trigger string) {
	svc, err := e.st.ServiceByID(d.ServiceID)
	if err != nil || svc == nil {
		e.log.Error("drill references missing service", "drill", d.ID)
		return
	}

	run, err := e.st.CreateDrillRun(d.ID)
	if err != nil {
		e.log.Error("create drill run", "err", err)
		return
	}
	e.bus.Publish("drill.started", map[string]any{
		"run_id": run.ID, "drill_id": d.ID, "service": svc.Name, "level": d.Level, "trigger": trigger,
	})

	budgets := parseBudgets(d.Budgets, d.Level)
	ctx, cancel := context.WithTimeout(parent, budgets.wallClock())
	defer cancel()

	evidence, err := newRecorder(filepath.Join(e.dataDir, "evidence"), run.ID)
	if err != nil {
		e.log.Error("evidence recorder", "err", err)
		return
	}
	evidence.onStep = e.progress
	workspace := filepath.Join(e.dataDir, scratchDir, run.ID)
	_ = os.MkdirAll(workspace, 0o700)
	defer os.RemoveAll(workspace)

	rc := &runContext{drill: d, service: *svc, budgets: budgets, evidence: evidence, metrics: map[string]any{}, workspace: workspace, outside: e.outside,
		tools: tools.New(e.st, filepath.Join(workspace, toolStateDir))}
	evidence.Step("start", fmt.Sprintf("drill L%d for service %s (trigger %s, budget %s)",
		d.Level, svc.Name, trigger, budgets.MaxWallClock), "", nil)

	start := time.Now()
	var runErr error
	if e.sim == nil && d.Level >= 2 {
		runErr = e.refreshSnapshots(ctx, rc)
	}
	switch {
	case runErr != nil:
	case e.sim != nil:
		runErr = e.sim(ctx, d.Level, svc.Name, func(name, detail string) { evidence.Step(name, detail, "", nil) })
	case d.Level == 0:
		runErr = e.runL0(ctx, rc)
	case d.Level == 1:
		runErr = e.runL1(ctx, rc)
	case d.Level == 2:
		runErr = e.runL2(ctx, rc)
	case d.Level == 3:
		runErr = e.runL3(ctx, rc)
	case d.Level == 4:
		runErr = e.runL4(ctx, rc)
	default:
		runErr = failf(FailInternal, "level %d not implemented in this version", d.Level)
	}
	elapsed := time.Since(start)
	recordToolState(rc)

	status, failureKind, summary := "passed", "", fmt.Sprintf("L%d passed in %s", d.Level, elapsed.Round(time.Second))
	if runErr != nil {
		status = "failed"
		failureKind = Classify(runErr)
		summary = evidence.scrub(runErr.Error())
		evidence.Step("result", "drill failed", "", runErr)
	} else {
		if note, _ := rc.metrics["evidence_note"].(string); note != "" {
			summary += "; " + note
		}
		evidence.Step("result", "drill passed", elapsed.Round(time.Millisecond).String(), nil)
	}

	rtoMS := elapsed.Milliseconds()
	metricsJSON, _ := json.Marshal(rc.metrics)
	bundle, err := evidence.Close()
	if err != nil {
		e.log.Error("pack evidence", "err", err)
		bundle = ""
	}
	if err := e.st.FinishDrillRun(run.ID, status, failureKind, &rtoMS, metricsJSON, bundle, summary); err != nil {
		e.log.Error("finish drill run", "err", err)
	}
	e.log.Info("drill finished", "service", svc.Name, "level", d.Level, "status", status, "dur", elapsed.Round(time.Millisecond))
	e.bus.Publish("drill.finished", map[string]any{
		"run_id": run.ID, "drill_id": d.ID, "service": svc.Name, "level": d.Level,
		"status": status, "failure_kind": failureKind, "rto_ms": rtoMS,
	})
	if e.notifier != nil {
		if final, err := e.st.DrillRunByID(run.ID); err == nil && final != nil {
			e.notifier.DrillFinished(*final, d, *svc)
		}
	}
}
