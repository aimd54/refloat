// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/store"
)

// sandboxBase is the name that every object of a drill's sandbox starts
// with. It is the same for each run of the drill.
func sandboxBase(level int, drillID string) string {
	if len(drillID) > 8 {
		drillID = drillID[:8]
	}
	return fmt.Sprintf("%sl%d-%s", DrillPrefix, level, drillID)
}

// RemoveSandbox removes the drill-labeled objects named base-*, whatever
// their age, and returns how many there were.
func (r *DockerRunner) RemoveSandbox(ctx context.Context, base string) (int, error) {
	if err := guardName(base); err != nil {
		return 0, err
	}
	prefix, removed := base+"-", 0

	containers, err := r.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: drillFilter()})
	if err != nil {
		return removed, r.explain(err)
	}
	for _, ct := range containers.Items {
		if len(ct.Names) == 0 || !strings.HasPrefix(strings.TrimPrefix(ct.Names[0], "/"), prefix) {
			continue
		}
		if err := r.RemoveContainer(ctx, ct.ID); err != nil {
			return removed, err
		}
		removed++
	}

	nets, err := r.cli.NetworkList(ctx, client.NetworkListOptions{Filters: drillFilter()})
	if err != nil {
		return removed, r.explain(err)
	}
	for _, n := range nets.Items {
		if !strings.HasPrefix(n.Name, prefix) {
			continue
		}
		if err := r.RemoveNetwork(ctx, n.Name); err != nil {
			return removed, err
		}
		removed++
	}

	vols, err := r.cli.VolumeList(ctx, client.VolumeListOptions{Filters: drillFilter()})
	if err != nil {
		return removed, r.explain(err)
	}
	for _, v := range vols.Items {
		if !strings.HasPrefix(v.Name, prefix) {
			continue
		}
		if err := r.RemoveVolume(ctx, v.Name); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// clearSandbox removes what an interrupted run of the same drill left on
// the runner. A drill never runs twice at once, so none of it is in use.
func clearSandbox(ctx context.Context, docker *DockerRunner, base string, rc *runContext) error {
	removed, err := docker.RemoveSandbox(ctx, base)
	if err != nil {
		return failf(FailStart, "remove the sandbox of an interrupted run: %v", err)
	}
	if removed > 0 {
		rc.evidence.Step("sandbox", "removed the sandbox of an interrupted run", fmt.Sprintf("%d objects", removed), nil)
	}
	return nil
}

// closeInterrupted ends the runs that were in progress when a previous
// process stopped: it removes their sandbox and records them as failed. A
// sandbox whose runner does not answer stays until the drill's next run.
func (e *Engine) closeInterrupted(ctx context.Context) error {
	runs, err := e.st.ListDrillRuns(store.DrillRunFilter{Status: "running", Limit: 1000})
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.StartedAt >= e.created {
			continue
		}
		summary := "interrupted: refloat stopped while the drill ran"
		d, err := e.st.DrillByID(run.DrillID)
		if err != nil {
			return err
		}
		if d != nil && d.Level >= 3 {
			removed, err := e.removeSandboxOf(ctx, *d)
			if err != nil {
				summary += "; its sandbox could not be removed yet"
				e.log.Warn("sandbox of an interrupted drill not removed", "drill", d.ID, "runner", d.Runner, "err", err)
			} else {
				e.log.Info("sandbox of an interrupted drill removed", "drill", d.ID, "runner", d.Runner, "removed", removed)
			}
		}
		if err := e.st.FinishDrillRun(run.ID, "failed", FailInternal, nil, nil, "", summary); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) removeSandboxOf(ctx context.Context, d store.Drill) (int, error) {
	docker, err := e.drillDockerFor(d.Runner)
	if err != nil {
		return 0, err
	}
	defer docker.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return docker.RemoveSandbox(ctx, sandboxBase(d.Level, d.ID))
}
