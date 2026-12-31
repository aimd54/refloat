// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"fmt"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/collect/resticcol"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

// defaultListTimeout bounds the reading of one repository's snapshot list.
const defaultListTimeout = 5 * time.Minute

// Refresher reads a repository's snapshot list into the graph (satisfied
// by *resticcol.Collector).
type Refresher interface {
	Refresh(ctx context.Context, row store.BackupRepo) error
}

// snapshotChoice is the snapshot a run restores a subject from.
type snapshotChoice struct {
	id    string
	bytes int64
	time  time.Time
}

// refreshSnapshots reads the snapshot list of every repository the service
// is mapped to. A repository that cannot be listed fails the drill. Without
// a Refresher, the transcript tells when each list was read.
func (e *Engine) refreshSnapshots(ctx context.Context, rc *runContext) error {
	repos, err := e.mappedRepos(rc.service.ID)
	if err != nil {
		return failf(FailInternal, "resolve mapped repos: %v", err)
	}
	for _, row := range repos {
		if e.lists == nil {
			read := "never"
			if node, err := e.g.NodeByKey(graph.KindBackupRepo, resticcol.NaturalKey(row)); err != nil {
				return failf(FailInternal, "read the inventory of repo %s: %v", row.ID, err)
			} else if node != nil {
				read = node.LastSeen
			}
			rc.evidence.Step("snapshots", fmt.Sprintf("using the snapshot list of repo %s read at %s", row.ID, read), "", nil)
			continue
		}
		if _, err := e.tools.Open(row.Kind); err != nil {
			return failf(FailInternal, "%v", err)
		}
		// Opening the repository registers its secrets with the evidence.
		if _, err := e.openRepo(row, rc.evidence); err != nil {
			return failf(FailRepoUnreachable, "credentials for %s: %v", row.ID, err)
		}
		listCtx, cancel := context.WithTimeout(ctx, e.listTimeout)
		err := e.lists.Refresh(listCtx, row)
		timedOut := listCtx.Err() != nil
		cancel()
		rc.evidence.Step("snapshots", fmt.Sprintf("read the snapshot list of %s repo %s", kindName(row), row.ID), "", err)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return failf(FailBudget, "budget exceeded while listing the snapshots of repo %s", row.ID)
		case timedOut:
			return failf(FailRepoUnreachable, "repo %s did not list its snapshots within %s", row.ID, e.listTimeout)
		default:
			return failf(listFailure(err), "list the snapshots of repo %s: %v", row.ID, err)
		}
	}
	return nil
}

// listSnapshots reads a repository's snapshot list for a check, which needs
// the list and not the graph. It uses the collector's tool: borg reads the
// metadata of every archive to list any with an empty cache.
func (e *Engine) listSnapshots(ctx context.Context, rc *runContext, row store.BackupRepo, repo backup.Repo) ([]backup.Snapshot, error) {
	tool, err := e.tools.Open(row.Kind)
	if err != nil {
		return nil, failf(FailInternal, "%v", err)
	}
	listCtx, cancel := context.WithTimeout(ctx, e.listTimeout)
	defer cancel()
	snaps, err := tool.Snapshots(listCtx, repo)
	rc.evidence.Step("snapshots", fmt.Sprintf("list the snapshots of %s repo %s", kindName(row), row.ID), fmt.Sprintf("%d snapshots", len(snaps)), err)
	switch {
	case err == nil:
		return snaps, nil
	case ctx.Err() != nil:
		return nil, failf(FailBudget, "budget exceeded while listing the snapshots of repo %s", row.ID)
	case listCtx.Err() != nil:
		return nil, failf(FailRepoUnreachable, "repo %s did not list its snapshots within %s", row.ID, e.listTimeout)
	}
	return nil, failf(listFailure(err), "list the snapshots of repo %s: %v", row.ID, err)
}

// chooseSnapshot picks the newest snapshot covering subj, names it in the
// transcript, and keeps to it for the rest of the run.
func (e *Engine) chooseSnapshot(rc *runContext, subj mapping.Subject) (snapshotChoice, error) {
	if c, ok := rc.chosen[subj]; ok {
		return c, nil
	}
	id, size, at, err := e.newestCoveringSnapshot(subj)
	if err != nil {
		return snapshotChoice{}, err
	}
	c := snapshotChoice{id: id, bytes: size, time: at}
	if rc.chosen == nil {
		rc.chosen = map[mapping.Subject]snapshotChoice{}
	}
	rc.chosen[subj] = c
	rc.evidence.Step("snapshots", fmt.Sprintf("newest snapshot of %s: %s, taken %s", subj.Path, id, at.UTC().Format(time.RFC3339)), "", nil)
	return c, nil
}
