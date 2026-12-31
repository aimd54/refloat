// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package resticcol inventories restic, borg and kopia repositories
// alike: snapshots, sizes, and the newest-snapshot timestamps that
// make RPO a measured number. (It began as restic's alone, and keeps
// "restic" as its collector name: settings and the API key off it.)
package resticcol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/borg"
	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

const (
	// maxSnapshotEntities caps how many recent snapshots become graph nodes
	// per repo; the full list is always in the observation payload.
	maxSnapshotEntities = 30
	// maxPathSets caps for how many different lists of backed-up paths the
	// newest snapshot becomes a node beyond that. A service has its own
	// paths, so its newest backup is there however busy the repository is.
	maxPathSets = 1000
)

// recent returns the snapshots that become graph nodes, out of a list sorted
// newest first.
func recent(snaps []backup.Snapshot) []backup.Snapshot {
	var out []backup.Snapshot
	seen := map[string]bool{}
	for i, s := range snaps {
		paths := slices.Sorted(slices.Values(s.Paths))
		key := strings.Join(paths, "\x00")
		if i < maxSnapshotEntities || (!seen[key] && len(seen) < maxPathSets) {
			out = append(out, s)
		}
		seen[key] = true
	}
	return out
}

// Opener returns the lister for a repository kind (restic, borg, kopia);
// *tools.Opener's Open satisfies it once adapted with ListerOf.
type Opener func(kind string) (backup.Lister, error)

type Collector struct {
	st   *store.Store
	g    *graph.Service
	box  *secret.Box
	open Opener
	log  *slog.Logger

	// mu lets one list at a time into the graph. recorded holds, per
	// repository, when the reading of its recorded list began.
	mu       sync.Mutex
	recorded map[string]time.Time
}

func New(st *store.Store, g *graph.Service, box *secret.Box, open Opener, log *slog.Logger) *Collector {
	return &Collector{st: st, g: g, box: box, open: open, log: log, recorded: map[string]time.Time{}}
}

// NewWithLister inventories every repository through l, whatever its
// kind. The demo mode uses it.
func NewWithLister(st *store.Store, g *graph.Service, box *secret.Box, log *slog.Logger, l backup.Lister) *Collector {
	return New(st, g, box, func(string) (backup.Lister, error) { return l, nil }, log)
}

// NaturalKey names a repository in the graph: "<kind>/<uri>". The address
// is as stored; store.MaskKey gives the form to show.
func NaturalKey(row store.BackupRepo) string { return kindOf(row) + "/" + row.URI }

func kindOf(row store.BackupRepo) string {
	if row.Kind == "" {
		return backup.KindRestic
	}
	return row.Kind
}

func (c *Collector) Name() string                   { return "restic" }
func (c *Collector) DefaultInterval() time.Duration { return time.Hour }

func (c *Collector) Run(ctx context.Context) (collect.Summary, error) {
	repos, err := c.st.ListBackupRepos()
	if err != nil {
		return collect.Summary{}, err
	}
	if len(repos) == 0 {
		return collect.Summary{Note: "no repositories configured"}, nil
	}

	var sum collect.Summary
	var failures []error
	for _, repoRow := range repos {
		n, e, status, err := c.readRepo(ctx, repoRow)
		sum.Entities += n
		sum.Edges += e
		if err != nil {
			failures = append(failures, err)
		}
		if err != nil && ctx.Err() != nil {
			// The run was cut short: its shutdown says nothing about the
			// repository, its time limit does. The rest was not read.
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				status.Error = "The backup tool did not finish in time."
				c.putStatus(repoRow, status)
			}
			break
		}
		c.putStatus(repoRow, status)
	}

	if _, err := c.g.SnapshotNow(store.Now()); err != nil {
		return sum, err
	}
	if len(failures) > 0 {
		return sum, errors.Join(failures...)
	}
	return sum, nil
}

// Refresh reads one repository's snapshot list into the graph, as Run
// does. It leaves out the size, which can take long to compute.
func (c *Collector) Refresh(ctx context.Context, row store.BackupRepo) error {
	runner, err := c.open(kindOf(row))
	if err != nil {
		return err
	}
	repo, err := c.openRepo(row)
	if err != nil {
		return err
	}
	began := time.Now()
	snaps, err := runner.Snapshots(ctx, *repo)
	if err != nil {
		return err
	}
	if _, _, err := c.record(row, began, snaps, nil); err != nil {
		return err
	}
	_, err = c.g.SnapshotNow(store.Now())
	return err
}

func (c *Collector) putStatus(row store.BackupRepo, status store.RepoStatus) {
	status.CheckedAt = store.Now()
	if err := c.st.PutRepoStatus(row.ID, status); err != nil {
		c.log.Error("persist repository status", "repo", row.ID, "err", err)
	}
}

// readRepo inventories one repository. The status and the error it
// returns are free of the repository's credentials.
func (c *Collector) readRepo(ctx context.Context, row store.BackupRepo) (int, int, store.RepoStatus, error) {
	repo := &backup.Repo{URI: row.URI}
	fail := func(n, e int, err error) (int, int, store.RepoStatus, error) {
		return n, e, store.RepoStatus{Error: repo.Reason(err)},
			fmt.Errorf("repo %s: %s", repo.Scrub(row.URI), repo.Scrub(err.Error()))
	}
	runner, err := c.open(kindOf(row))
	if err != nil {
		return fail(0, 0, err)
	}
	opened, err := c.openRepo(row)
	if err != nil {
		return fail(0, 0, err)
	}
	repo = opened
	began := time.Now()
	snaps, err := runner.Snapshots(ctx, *repo)
	if err != nil {
		return fail(0, 0, err)
	}
	n, e, err := c.collectRepo(ctx, runner, row, repo, began, snaps)
	if err != nil {
		return fail(n, e, err)
	}
	finished, unfinished := backup.Finished(snaps)
	return n, e, store.RepoStatus{
		OK: true, Snapshots: len(finished), Unfinished: unfinished,
		Partial: kindOf(row) == backup.KindBorg && len(snaps) >= borg.History,
	}, nil
}

func (c *Collector) collectRepo(ctx context.Context, runner backup.Lister, row store.BackupRepo, repo *backup.Repo, began time.Time, snaps []backup.Snapshot) (int, int, error) {
	stats, statsErr := runner.Stats(ctx, *repo)
	if statsErr != nil {
		c.log.Warn("restic stats failed; continuing with snapshots only", "err", statsErr)
	}
	return c.record(row, began, snaps, stats)
}

// record puts a repository's snapshot list, read from began on, into the
// graph, and drops what the list no longer holds. Unfinished snapshots stay
// out of the graph, hence out of RPO and drills. A list older than the
// recorded one is not written. stats may be nil.
func (c *Collector) record(row store.BackupRepo, began time.Time, listed []backup.Snapshot, stats *backup.RepoStats) (int, int, error) {
	sort.Slice(listed, func(i, j int) bool { return listed[i].Time.After(listed[j].Time) })

	c.mu.Lock()
	defer c.mu.Unlock()
	snaps, _ := backup.Finished(listed)
	if began.Before(c.recorded[row.ID]) {
		n := len(recent(snaps))
		return n + 1, n, nil
	}

	ts := store.Now()
	source := kindOf(row) + ":" + row.ID
	displayURI := secret.MaskAddress(row.URI)

	repoAttrs := map[string]any{
		"kind":           kindOf(row),
		"uri":            displayURI,
		"repo_id":        row.ID,
		"snapshot_count": len(snaps),
	}
	if len(snaps) > 0 {
		newest := snaps[0]
		repoAttrs["newest_snapshot_id"] = newest.ShortID
		repoAttrs["newest_snapshot_time"] = newest.Time.UTC().Format(time.RFC3339)
		repoAttrs["newest_snapshot_paths"] = newest.Paths
	}
	if stats != nil {
		repoAttrs["total_size_bytes"] = stats.TotalSize
		repoAttrs["total_file_count"] = stats.TotalFileCount
	} else if err := c.keepSize(row, repoAttrs); err != nil {
		return 0, 0, err
	}

	nEnt, nEdg := 0, 0
	repoID, err := c.g.UpsertNode(ts, graph.KindBackupRepo, NaturalKey(row), source, repoAttrs)
	if err != nil {
		return nEnt, nEdg, err
	}
	nEnt++

	for _, snap := range recent(snaps) {
		attrs := map[string]any{
			"short_id": snap.ShortID,
			"time":     snap.Time.UTC().Format(time.RFC3339),
			"paths":    snap.Paths,
			"tags":     snap.Tags,
			"hostname": snap.Hostname,
		}
		if snap.Summary != nil {
			attrs["bytes_processed"] = snap.Summary.TotalBytesProcessed
			attrs["files_processed"] = snap.Summary.TotalFilesProcessed
		}
		snapID, err := c.g.UpsertNode(ts, graph.KindBackupSnapshot,
			NaturalKey(row)+"@"+snap.ID, source, attrs)
		if err != nil {
			return nEnt, nEdg, err
		}
		nEnt++
		if err := c.g.UpsertEdge(ts, graph.EdgeInput{
			Src: snapID, Dst: repoID, Kind: graph.EdgeMemberOf,
			Provenance: graph.ProvObserved, Source: source, Confidence: 1,
			RuleID: kindOf(row) + ".snapshot",
		}); err != nil {
			return nEnt, nEdg, err
		}
		nEdg++
	}

	payload, err := json.Marshal(map[string]any{
		"uri":       displayURI,
		"snapshots": listed,
		"stats":     stats,
	})
	if err != nil {
		return nEnt, nEdg, err
	}
	if _, err := c.st.InsertObservation(kindOf(row), row.ID, ts, collect.Compress(payload)); err != nil {
		return nEnt, nEdg, err
	}

	if _, _, err := c.g.Reconcile(source, ts); err != nil {
		return nEnt, nEdg, err
	}
	c.recorded[row.ID] = began
	return nEnt, nEdg, nil
}

// keepSize copies the last known size of a repository into attrs.
func (c *Collector) keepSize(row store.BackupRepo, attrs map[string]any) error {
	prior, err := c.g.NodeByKey(graph.KindBackupRepo, NaturalKey(row))
	if err != nil || prior == nil {
		return err
	}
	var known map[string]json.RawMessage
	if err := json.Unmarshal(prior.Attrs, &known); err != nil {
		return err
	}
	for _, key := range []string{"total_size_bytes", "total_file_count"} {
		if v, ok := known[key]; ok {
			attrs[key] = v
		}
	}
	return nil
}

// openRepo assembles credentials from the encrypted secret store.
func (c *Collector) openRepo(row store.BackupRepo) (*backup.Repo, error) {
	repo := &backup.Repo{URI: row.URI, Env: map[string]string{}}

	ct, found, err := c.st.Secret(row.PasswordSecret)
	if err != nil {
		return nil, err
	}
	if found {
		pw, err := c.box.Decrypt(ct)
		if err != nil {
			return nil, fmt.Errorf("decrypt repository password: %w", err)
		}
		repo.Password = string(pw)
	}

	for _, name := range row.EnvKeys {
		ct, found, err := c.st.Secret(row.SecretKeyPrefix() + "env." + name)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		val, err := c.box.Decrypt(ct)
		if err != nil {
			return nil, fmt.Errorf("decrypt env %s: %w", name, err)
		}
		repo.Env[name] = string(val)
	}
	return repo, nil
}
