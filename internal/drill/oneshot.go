// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"fmt"

	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

// Entry points for the one-shot CLI (refloat rehearse), which drives
// the engine without the scheduler, the API or the event bus.

// CoveringSubject reports which slice of a backup restores a mount:
// the candidate L4 would pick (coveringSubject), narrowed to the
// deeper of the mount source and the snapshot path, so a confirmed
// mapping names exactly what L4 will restore.
func CoveringSubject(source string, candidates []mapping.Subject) (mapping.Subject, bool) {
	subj, dumpPath, _, ok := coveringSubject(source, candidates)
	if !ok {
		return mapping.Subject{}, false
	}
	return mapping.Subject{RepoID: subj.RepoID, Path: dumpPath}, true
}

// RunSync executes one drill in the caller's goroutine and returns the
// finished run. Cancelling ctx aborts the drill; the sandbox teardown
// still runs on its own deadline. It shares the engine's one-drill-at-
// a-time semaphore with scheduled runs.
func (e *Engine) RunSync(ctx context.Context, drillID, trigger string) (*store.DrillRun, error) {
	d, err := e.st.DrillByID(drillID)
	if err != nil {
		return nil, err
	}
	if d == nil {
		return nil, fmt.Errorf("drill %s not found", drillID)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case e.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-e.sem }()

	e.executeCtx(ctx, *d, trigger)

	runs, err := e.st.ListDrillRuns(store.DrillRunFilter{DrillID: d.ID, Limit: 1})
	if err != nil {
		return nil, err
	}
	if len(runs) == 0 || runs[0].FinishedAt == nil {
		return nil, fmt.Errorf("drill %s did not record a finished run (see the log)", d.ID)
	}
	return &runs[0], nil
}

// Ping checks that the runner's Docker engine answers.
func (r *DockerRunner) Ping(ctx context.Context) error {
	_, err := r.cli.Ping(ctx, client.PingOptions{})
	return r.explain(err)
}
