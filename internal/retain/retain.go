// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package retain enforces retention: observations, drill evidence
// bundles, and runbook exports are pruned on a schedule. Drill *results*
// (status, RTO, metrics) are never deleted, only their bulky evidence;
// restored data is user PII by definition, so short evidence retention
// is a security posture, not just disk hygiene (design doc, "Security
// model and threat considerations").
package retain

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/aimd54/refloat/internal/store"
)

// Policy lives under settings key "retention.policy".
type Policy struct {
	ObservationDays int `json:"observation_days"` // raw collector payloads
	EvidenceDays    int `json:"evidence_days"`    // drill evidence bundles
	ExportsKeep     int `json:"exports_keep"`     // runbook exports to keep
	ChangeDays      int `json:"change_days"`      // drift-timeline history
}

func (p Policy) withDefaults() Policy {
	if p.ObservationDays <= 0 {
		p.ObservationDays = 14
	}
	if p.EvidenceDays <= 0 {
		p.EvidenceDays = 90
	}
	if p.ExportsKeep <= 0 {
		p.ExportsKeep = 10
	}
	if p.ChangeDays <= 0 {
		p.ChangeDays = 90
	}
	return p
}

type Janitor struct {
	st  *store.Store
	log *slog.Logger
}

func New(st *store.Store, log *slog.Logger) *Janitor {
	return &Janitor{st: st, log: log}
}

// Start runs a sweep shortly after boot, then daily.
func (j *Janitor) Start(ctx context.Context) {
	select {
	case <-time.After(2 * time.Minute):
		j.Sweep(time.Now())
	case <-ctx.Done():
		return
	}
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			j.Sweep(time.Now())
		case <-ctx.Done():
			return
		}
	}
}

// Sweep applies the policy once. Failures are logged, never fatal:
// retention must not take the service down.
func (j *Janitor) Sweep(now time.Time) {
	policy := Policy{}
	if _, err := j.st.GetSetting("retention.policy", &policy); err != nil {
		j.log.Error("retention: load policy", "err", err)
		return
	}
	policy = policy.withDefaults()

	obsCutoff := store.FormatTime(now.AddDate(0, 0, -policy.ObservationDays))
	if n, err := j.st.PruneObservations(obsCutoff); err != nil {
		j.log.Error("retention: prune observations", "err", err)
	} else if n > 0 {
		j.log.Info("retention: observations pruned", "count", n, "older_than_days", policy.ObservationDays)
	}

	chCutoff := store.FormatTime(now.AddDate(0, 0, -policy.ChangeDays))
	if n, err := j.st.PruneGraphChanges(chCutoff); err != nil {
		j.log.Error("retention: prune graph changes", "err", err)
	} else if n > 0 {
		j.log.Info("retention: graph changes pruned", "count", n, "older_than_days", policy.ChangeDays)
	}

	evCutoff := store.FormatTime(now.AddDate(0, 0, -policy.EvidenceDays))
	refs, err := j.st.DrillRunsWithEvidenceBefore(evCutoff)
	if err != nil {
		j.log.Error("retention: list evidence", "err", err)
	}
	for _, ref := range refs {
		if err := os.Remove(ref.Path); err != nil && !os.IsNotExist(err) {
			j.log.Error("retention: remove evidence bundle", "path", ref.Path, "err", err)
			continue
		}
		if err := j.st.ClearDrillRunEvidence(ref.RunID); err != nil {
			j.log.Error("retention: clear evidence ref", "run", ref.RunID, "err", err)
		}
	}
	if len(refs) > 0 {
		j.log.Info("retention: evidence bundles pruned", "count", len(refs), "older_than_days", policy.EvidenceDays)
	}

	exports, err := j.st.ListRunbookExports()
	if err != nil {
		j.log.Error("retention: list exports", "err", err)
		return
	}
	if len(exports) > policy.ExportsKeep {
		for _, exp := range exports[policy.ExportsKeep:] { // list is newest-first
			if err := os.RemoveAll(exp.Path); err != nil {
				j.log.Error("retention: remove export dir", "path", exp.Path, "err", err)
				continue
			}
			if err := j.st.DeleteRunbookExport(exp.ID); err != nil {
				j.log.Error("retention: delete export row", "id", exp.ID, "err", err)
			}
		}
		j.log.Info("retention: runbook exports pruned", "removed", len(exports)-policy.ExportsKeep, "kept", policy.ExportsKeep)
	}
}
