// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package mapping

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// RPOPolicy is stored under settings key "rpo.policy"; hours per tier.
type RPOPolicy struct {
	GoldHours   int `json:"gold_hours"`
	SilverHours int `json:"silver_hours"`
	BronzeHours int `json:"bronze_hours"`
}

func defaultRPOPolicy() RPOPolicy {
	return RPOPolicy{GoldHours: 24, SilverHours: 72, BronzeHours: 168}
}

func (p RPOPolicy) hoursFor(tier string) int {
	switch tier {
	case "gold":
		return p.GoldHours
	case "bronze":
		return p.BronzeHours
	default:
		return p.SilverHours
	}
}

// RPO is the measured recovery-point state of one service. Unmapped
// services report Mapped=false and no number: "unknown" is an honest
// answer, an invented one is not (G4, evidence over vibes).
type RPO struct {
	Mapped          bool   `json:"mapped"`
	MeasuredSeconds *int64 `json:"measured_seconds,omitempty"`
	NewestSnapshot  string `json:"newest_snapshot,omitempty"`
	PolicySeconds   int64  `json:"policy_seconds"`
	Breach          bool   `json:"breach"`
}

// RPOForServices computes measured RPO for every service in one pass.
func (m *Mapper) RPOForServices(now time.Time) (map[string]RPO, error) {
	policy := defaultRPOPolicy()
	if _, err := m.st.GetSetting("rpo.policy", &policy); err != nil {
		return nil, err
	}

	services, err := m.st.ListServices()
	if err != nil {
		return nil, err
	}
	newestByRepoPath, err := m.newestSnapshotTimes()
	if err != nil {
		return nil, err
	}

	out := map[string]RPO{}
	for _, svc := range services {
		rpo := RPO{PolicySeconds: int64(policy.hoursFor(svc.Tier)) * 3600}
		mappings, err := m.st.ListMappings(store.MappingFilter{ServiceID: svc.ID, Statuses: []string{"confirmed"}})
		if err != nil {
			return nil, err
		}
		var newest time.Time
		for _, mp := range mappings {
			subject, err := ParseSubject(mp.Subject)
			if err != nil {
				continue
			}
			rpo.Mapped = true
			if t, ok := newestCovering(newestByRepoPath[subject.RepoID], subject.Path); ok && t.After(newest) {
				newest = t
			}
		}
		if rpo.Mapped && !newest.IsZero() {
			age := int64(now.Sub(newest).Seconds())
			rpo.MeasuredSeconds = &age
			rpo.NewestSnapshot = newest.UTC().Format(time.RFC3339)
			rpo.Breach = age > rpo.PolicySeconds
		} else if rpo.Mapped {
			// Mapped but no covering snapshot anymore: that IS a breach.
			rpo.Breach = true
		}
		out[svc.ID] = rpo
	}
	return out, nil
}

// newestSnapshotTimes indexes, per repo, the newest snapshot time for
// each backed-up path.
func (m *Mapper) newestSnapshotTimes() (map[string]map[string]time.Time, error) {
	repos, err := m.st.ListBackupRepos()
	if err != nil {
		return nil, err
	}
	uriToID := map[string]string{}
	for _, r := range repos {
		uriToID[repoKey(r)] = r.ID
	}
	snaps, err := m.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindBackupSnapshot}})
	if err != nil {
		return nil, err
	}

	out := map[string]map[string]time.Time{}
	for _, snap := range snaps {
		uri, ok := snapshotRepoKey(snap.NaturalKey)
		if !ok {
			continue
		}
		repoID, ok := uriToID[uri]
		if !ok {
			continue
		}
		var attrs struct {
			Time  string   `json:"time"`
			Paths []string `json:"paths"`
		}
		if err := json.Unmarshal(snap.Attrs, &attrs); err != nil {
			continue
		}
		t, err := time.Parse(time.RFC3339, attrs.Time)
		if err != nil {
			continue
		}
		if out[repoID] == nil {
			out[repoID] = map[string]time.Time{}
		}
		for _, p := range attrs.Paths {
			if t.After(out[repoID][p]) {
				out[repoID][p] = t
			}
		}
	}
	return out, nil
}

// newestCovering finds the newest snapshot whose path covers the mapped
// path: identical, a parent of it, or inside it.
func newestCovering(byPath map[string]time.Time, mapped string) (time.Time, bool) {
	var newest time.Time
	for p, t := range byPath {
		if p == mapped || strings.HasPrefix(mapped, p+"/") || strings.HasPrefix(p, mapped+"/") {
			if t.After(newest) {
				newest = t
			}
		}
	}
	return newest, !newest.IsZero()
}
