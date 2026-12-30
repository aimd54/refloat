// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package demo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"time"

	"github.com/aimd54/refloat/internal/restic"
)

// The simulated repositories, by URI: a local restic repository and an
// offsite kopia one.
const (
	LocalRepo   = "/mnt/backup/restic"
	OffsiteRepo = "s3:s3.example.com/demo-lab-offsite"
)

// A job is one backup schedule: the paths it saves, how often, and how
// long ago its last snapshot ran when the demo started. A stalled job
// stopped then and takes no new snapshots.
type job struct {
	repo    string
	name    string
	paths   []string
	tags    []string
	every   time.Duration
	lastAgo time.Duration
	stalled bool
	bytes   int64
}

var jobs = []job{
	{repo: LocalRepo, name: "photos", paths: []string{"/srv/photos/library", "/srv/photos/config"}, every: 6 * time.Hour, lastAgo: 2 * time.Hour, bytes: 412 << 30},
	{repo: LocalRepo, name: "photos-db", paths: []string{volumePath("photos-pgdata")}, every: 6 * time.Hour, lastAgo: 2 * time.Hour, bytes: 3 << 30},
	{repo: LocalRepo, name: "paperwork", paths: []string{"/srv/paperwork/media", volumePath("paperwork-pgdata")}, every: 24 * time.Hour, lastAgo: 4*24*time.Hour + 3*time.Hour, stalled: true, bytes: 18 << 30},
	{repo: LocalRepo, name: "vault", paths: []string{"/srv/vault/data"}, every: 24 * time.Hour, lastAgo: 5 * time.Hour, bytes: 120 << 20},
	{repo: LocalRepo, name: "ha-nightly", paths: []string{"/mnt/data/home-automation"}, every: 24 * time.Hour, lastAgo: 7 * time.Hour, bytes: 900 << 20},
	{repo: OffsiteRepo, name: "photos-offsite", paths: []string{"/srv/photos/library"}, every: 7 * 24 * time.Hour, lastAgo: 2 * 24 * time.Hour, bytes: 410 << 30},
	{repo: OffsiteRepo, name: "media-config", paths: []string{"/srv/backup-staging/media-server-config"}, every: 7 * 24 * time.Hour, lastAgo: 3 * 24 * time.Hour, bytes: 2 << 30},
}

// Restic lists the simulated repositories' snapshots, whichever tool
// each stands for. Snapshot times are
// fixed relative to the demo's start, and the jobs that are not stalled
// keep taking snapshots as time passes, so measured RPO stays live.
type Restic struct {
	start time.Time
	now   func() time.Time
}

// NewRestic anchors the repositories' history at start.
func NewRestic(start time.Time) *Restic { return &Restic{start: start, now: time.Now} }

// history is how many past snapshots each job keeps. Kept small: every
// snapshot is a node in its repository's frame on the graph.
const history = 3

func (r *Restic) Snapshots(_ context.Context, repo restic.Repo) ([]restic.Snapshot, error) {
	now := r.now()
	var out []restic.Snapshot
	for _, j := range jobs {
		if j.repo != repo.URI {
			continue
		}
		anchor := r.start.Add(-j.lastAgo)
		last := 0
		if !j.stalled && now.After(anchor) {
			last = int(now.Sub(anchor) / j.every)
		}
		for k := last - history + 1; k <= last; k++ {
			t := anchor.Add(time.Duration(k) * j.every)
			id := digest(fmt.Sprintf("%s/%s/%d", j.repo, j.name, k))
			out = append(out, restic.Snapshot{
				ID: id, ShortID: id[:8], Time: t.UTC(),
				Paths: j.paths, Hostname: "lab-host", Tags: append([]string{j.name}, j.tags...),
				Summary: &restic.SnapshotSummary{TotalBytesProcessed: j.bytes, TotalFilesProcessed: j.bytes / (2 << 20)},
			})
		}
	}
	if out == nil {
		return nil, fmt.Errorf("repository %s not found", repo.URI)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Time.Before(out[b].Time) })
	return out, nil
}

func (r *Restic) Stats(_ context.Context, repo restic.Repo) (*restic.RepoStats, error) {
	var st restic.RepoStats
	for _, j := range jobs {
		if j.repo == repo.URI {
			st.TotalSize += j.bytes
			st.TotalFileCount += j.bytes / (2 << 20)
			st.SnapshotsCount += history
		}
	}
	return &st, nil
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
