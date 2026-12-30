// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package drill is the verification engine (design doc, "Drill
// engine"): scheduled, isolated, budgeted drills that prove, with
// evidence, that a service can come back.
package drill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Failure taxonomy (design doc, "Drill engine"). Each kind maps to
// distinct user guidance; integrity_error extends the design list for
// L1 checks that reach the repo fine but find it structurally damaged.
const (
	FailRepoUnreachable = "repo_unreachable"
	FailSnapshotMissing = "snapshot_missing"
	FailIntegrity       = "integrity_error"
	FailRestore         = "restore_error"
	FailStart           = "start_failure"
	FailProbe           = "probe_failure"
	FailBudget          = "budget_exceeded"
	FailInternal        = "internal_error"
)

// Failure carries a taxonomy kind with the underlying error.
type Failure struct {
	Kind string
	Err  error
}

func (f *Failure) Error() string { return fmt.Sprintf("%s: %v", f.Kind, f.Err) }
func (f *Failure) Unwrap() error { return f.Err }

func failf(kind, format string, args ...any) *Failure {
	return &Failure{Kind: kind, Err: fmt.Errorf(format, args...)}
}

// Fail builds a Failure of the given kind, for a Simulator.
func Fail(kind, format string, args ...any) *Failure { return failf(kind, format, args...) }

// Classify maps any error from a level implementation to its taxonomy
// kind for the drill_runs record.
func Classify(err error) string {
	var f *Failure
	if errors.As(err, &f) {
		return f.Kind
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return FailBudget
	}
	return FailInternal
}

// Budgets bound a drill's cost (the hard safety rails in the design
// doc's "Drill engine"). Zero values fall back to per-level defaults.
type Budgets struct {
	MaxWallClock string `json:"max_wall_clock,omitempty"` // Go duration, e.g. "30m"
	MaxScratchMB int64  `json:"max_scratch_mb,omitempty"`
	SampleFiles  int    `json:"sample_files,omitempty"` // L2
}

func parseBudgets(raw json.RawMessage, level int) Budgets {
	var b Budgets
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &b)
	}
	if b.MaxWallClock == "" {
		switch level {
		case 0:
			b.MaxWallClock = "5m"
		case 1:
			b.MaxWallClock = "20m"
		case 4:
			b.MaxWallClock = "45m" // full restores + stack boot need headroom
		default:
			b.MaxWallClock = "30m"
		}
	}
	if b.MaxScratchMB == 0 {
		b.MaxScratchMB = 10 * 1024 // 10 GiB
		if level == 4 {
			b.MaxScratchMB = 20 * 1024 // full data restores, not samples
		}
	}
	if b.SampleFiles == 0 {
		b.SampleFiles = 5
	}
	return b
}

func (b Budgets) wallClock() time.Duration {
	d, err := time.ParseDuration(b.MaxWallClock)
	if err != nil || d <= 0 {
		return 30 * time.Minute
	}
	return d
}

// DefaultSchedule returns the level's default cron expression.
func DefaultSchedule(level int) string {
	switch level {
	case 0:
		return "0 4 * * *" // daily 04:00
	case 1:
		return "0 3 * * *" // daily 03:00
	case 2:
		return "30 3 * * 0" // weekly Sun 03:30
	case 3:
		return "0 4 * * 0" // weekly Sun 04:00
	default:
		return "0 5 1 * *"
	}
}

// inWindow reports whether now falls inside the allowed HH:MM window;
// an empty window means always allowed. Windows may wrap midnight.
func inWindow(now time.Time, start, end string) bool {
	if start == "" || end == "" {
		return true
	}
	parse := func(s string) (int, bool) {
		var h, m int
		if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil {
			return 0, false
		}
		return h*60 + m, true
	}
	s, okS := parse(start)
	e, okE := parse(end)
	if !okS || !okE {
		return true
	}
	cur := now.Hour()*60 + now.Minute()
	if s <= e {
		return cur >= s && cur < e
	}
	return cur >= s || cur < e // wraps midnight
}
