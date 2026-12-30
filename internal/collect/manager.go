// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package collect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aimd54/refloat/internal/store"
)

// Publisher is the SSE fan-out (satisfied by *server.Bus).
type Publisher interface {
	Publish(eventType string, data any)
}

// Summary is what a collector run reports.
type Summary struct {
	Entities int    `json:"entities"`
	Edges    int    `json:"edges"`
	Note     string `json:"note,omitempty"`
}

// Collector is a pull-based source of observations.
type Collector interface {
	Name() string
	DefaultInterval() time.Duration
	Run(ctx context.Context) (Summary, error)
}

// Status is persisted per collector under settings key
// "status.collector.<name>" and served by GET /api/v1/collectors.
type Status struct {
	LastRun    string `json:"last_run,omitempty"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Entities   int    `json:"entities"`
	Edges      int    `json:"edges"`
}

// collectorSettings is the user-editable part, under "collector.<name>".
type collectorSettings struct {
	Enabled         *bool `json:"enabled,omitempty"`
	IntervalMinutes int   `json:"interval_minutes,omitempty"`
}

const runTimeout = 10 * time.Minute

type Manager struct {
	st  *store.Store
	bus Publisher
	log *slog.Logger

	// AfterRun, when set, is invoked after every successful collector
	// run (mapping refresh hooks in here). Set before Start.
	AfterRun func(ctx context.Context, collector string)

	mu         sync.Mutex
	collectors map[string]Collector
	triggers   map[string]chan struct{}
	requested  map[string]bool   // a run was asked for and has not begun
	running    map[string]string // when the current run began
}

func NewManager(st *store.Store, bus Publisher, log *slog.Logger) *Manager {
	return &Manager{
		st:         st,
		bus:        bus,
		log:        log,
		collectors: map[string]Collector{},
		triggers:   map[string]chan struct{}{},
		requested:  map[string]bool{},
		running:    map[string]string{},
	}
}

func (m *Manager) Register(c Collector) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.collectors[c.Name()] = c
	m.triggers[c.Name()] = make(chan struct{}, 1)
}

// Start launches one loop per collector and blocks until ctx is done.
func (m *Manager) Start(ctx context.Context) {
	m.mu.Lock()
	names := make([]string, 0, len(m.collectors))
	for name := range m.collectors {
		names = append(names, name)
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			m.loop(ctx, name)
		}(name)
	}
	wg.Wait()
}

func (m *Manager) loop(ctx context.Context, name string) {
	// First run shortly after startup so a fresh install shows data fast.
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-m.triggers[name]:
		}
		if m.enabled(name) {
			m.runOne(ctx, name)
		} else {
			m.mu.Lock()
			m.requested[name] = false
			m.mu.Unlock()
		}
		timer.Reset(m.interval(name))
	}
}

// ErrDisabled is returned for a run of a collector that is switched off.
var ErrDisabled = errors.New("disabled in its settings")

// RunNow triggers an immediate run (used by the API and the wizard). A
// request made during a run is served by one more run after it.
func (m *Manager) RunNow(name string) error {
	m.mu.Lock()
	trigger, ok := m.triggers[name]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("unknown collector %q", name)
	}
	if !m.enabled(name) {
		return fmt.Errorf("collector %q: %w", name, ErrDisabled)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requested[name] = true
	select {
	case trigger <- struct{}{}:
	default: // a trigger is already pending
	}
	return nil
}

// Awaited reports whether a result dated at (empty for none) is about to
// be replaced: a run is requested, or the current one began after it.
func (m *Manager) Awaited(name, at string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	began := m.running[name]
	return m.requested[name] || (began != "" && at < began)
}

func (m *Manager) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.collectors))
	for n := range m.collectors {
		names = append(names, n)
	}
	return names
}

func (m *Manager) Statuses() (map[string]Status, error) {
	out := map[string]Status{}
	for _, name := range m.Names() {
		var st Status
		if _, err := m.st.GetSetting("status.collector."+name, &st); err != nil {
			return nil, err
		}
		out[name] = st
	}
	return out, nil
}

func (m *Manager) runOne(ctx context.Context, name string) {
	m.mu.Lock()
	c := m.collectors[name]
	if m.running[name] != "" {
		m.mu.Unlock()
		return
	}
	m.requested[name] = false
	m.running[name] = store.Now()
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.running[name] = ""
		m.mu.Unlock()
	}()

	runCtx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()

	m.bus.Publish("collector.started", map[string]string{"collector": name})
	start := time.Now()
	summary, err := c.Run(runCtx)
	status := Status{
		LastRun:    store.Now(),
		OK:         err == nil,
		DurationMS: time.Since(start).Milliseconds(),
		Entities:   summary.Entities,
		Edges:      summary.Edges,
	}
	if err != nil {
		status.Error = err.Error()
		m.log.Warn("collector run failed", "collector", name, "err", err)
	} else {
		m.log.Info("collector run finished", "collector", name,
			"entities", summary.Entities, "edges", summary.Edges, "dur", time.Since(start).Round(time.Millisecond))
	}
	if err := m.st.PutSetting("status.collector."+name, status); err != nil {
		m.log.Error("persist collector status", "collector", name, "err", err)
	}
	m.bus.Publish("collector.finished", map[string]any{"collector": name, "status": status})

	if err == nil && m.AfterRun != nil {
		m.AfterRun(ctx, name)
	}
}

func (m *Manager) enabled(name string) bool {
	var cs collectorSettings
	if _, err := m.st.GetSetting("collector."+name, &cs); err != nil {
		m.log.Error("read collector settings", "collector", name, "err", err)
		return false
	}
	return cs.Enabled == nil || *cs.Enabled
}

func (m *Manager) interval(name string) time.Duration {
	var cs collectorSettings
	_, _ = m.st.GetSetting("collector."+name, &cs)
	if cs.IntervalMinutes > 0 {
		return time.Duration(cs.IntervalMinutes) * time.Minute
	}
	m.mu.Lock()
	c := m.collectors[name]
	m.mu.Unlock()
	return c.DefaultInterval()
}
