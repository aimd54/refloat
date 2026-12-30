// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package score implements the Restore Confidence Score (design doc,
// "Restore Confidence Score"). The formula is deliberately public and
// every input ships with the result: evidence over vibes means
// showing the arithmetic.
//
//	score = W(depth) × recency_decay(Δt, τ) × rpo_factor × volume_coverage
package score

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

// Weights are stored under settings key "score.weights" and fall back
// to these published defaults (the design doc's open question on the
// weights: the defaults are meant to be bikeshedded in the open).
type Weights struct {
	Levels      [5]float64         `json:"levels"` // W per deepest-passed level L0..L4
	TauDays     float64            `json:"tau_days"`
	TierWeights map[string]float64 `json:"tier_weights"`
}

func DefaultWeights() Weights {
	return Weights{
		Levels:      [5]float64{0.2, 0.4, 0.6, 0.8, 1.0},
		TauDays:     45,
		TierWeights: map[string]float64{"gold": 3, "silver": 2, "bronze": 1},
	}
}

// Inputs are the visible factors behind a score.
type Inputs struct {
	DeepestLevel   int     `json:"deepest_level"` // -1 when nothing ever passed
	LastPass       string  `json:"last_pass,omitempty"`
	WDepth         float64 `json:"w_depth"`
	RecencyDecay   float64 `json:"recency_decay"`
	RPOFactor      float64 `json:"rpo_factor"`
	VolumeCoverage float64 `json:"volume_coverage"`
}

type Result struct {
	Score  int    `json:"score"` // 0–100
	Inputs Inputs `json:"inputs"`
}

type Computer struct {
	st *store.Store
}

func New(st *store.Store) *Computer { return &Computer{st: st} }

func (c *Computer) weights() Weights {
	w := DefaultWeights()
	_, _ = c.st.GetSetting("score.weights", &w)
	if w.TauDays <= 0 {
		w.TauDays = 45
	}
	return w
}

// ForService computes the score with its inputs.
func (c *Computer) ForService(svc store.Service, rpo mapping.RPO, now time.Time) (Result, error) {
	w := c.weights()
	in := Inputs{DeepestLevel: -1, RPOFactor: rpoFactor(rpo), VolumeCoverage: 1}

	passes, err := c.st.LatestPassedRuns(svc.ID)
	if err != nil {
		return Result{}, err
	}
	var lastPass time.Time
	for level, run := range passes {
		if level > in.DeepestLevel {
			in.DeepestLevel = level
			if run.FinishedAt != nil {
				if t, err := time.Parse(time.RFC3339Nano, *run.FinishedAt); err == nil {
					lastPass = t
				}
			}
		}
	}
	if in.DeepestLevel >= 0 {
		in.WDepth = w.Levels[min(in.DeepestLevel, 4)]
		in.LastPass = lastPass.UTC().Format(time.RFC3339)
		ageDays := now.Sub(lastPass).Hours() / 24
		in.RecencyDecay = math.Pow(0.5, ageDays/w.TauDays)
	}

	coverage, err := c.volumeCoverage(svc.ID)
	if err != nil {
		return Result{}, err
	}
	in.VolumeCoverage = coverage

	raw := in.WDepth * in.RecencyDecay * in.RPOFactor * in.VolumeCoverage
	return Result{Score: int(math.Round(raw * 100)), Inputs: in}, nil
}

// LabScore aggregates per-service scores weighted by criticality tier.
func (c *Computer) LabScore(results map[string]Result, services []store.Service) int {
	w := c.weights()
	var sum, weightSum float64
	for _, svc := range services {
		tw := w.TierWeights[svc.Tier]
		if tw == 0 {
			tw = 1
		}
		sum += float64(results[svc.ID].Score) * tw
		weightSum += tw
	}
	if weightSum == 0 {
		return 0
	}
	return int(math.Round(sum / weightSum))
}

// rpoFactor penalizes backups older than the service's policy: 1 within
// policy, then policy/age, floored at 0.1. Unmapped services get 0:
// no evidence of any backup is not a neutral state.
func rpoFactor(rpo mapping.RPO) float64 {
	if !rpo.Mapped {
		return 0
	}
	if rpo.MeasuredSeconds == nil {
		return 0.1 // mapped but no covering snapshot: barely better than nothing
	}
	age := float64(*rpo.MeasuredSeconds)
	policy := float64(rpo.PolicySeconds)
	if age <= policy || policy == 0 {
		return 1
	}
	return math.Max(0.1, policy/age)
}

// volumeCoverage is the fraction of the service's writable mounts whose
// data is covered by a confirmed backup mapping. Stateless services
// (no writable mounts) count as fully covered.
func (c *Computer) volumeCoverage(serviceID string) (float64, error) {
	members, err := c.st.ServiceMembers(serviceID)
	if err != nil {
		return 0, err
	}
	type mount struct{ volName, source string }
	var mounts []mount
	for _, m := range members {
		if m.Kind != "Container" {
			continue
		}
		var attrs struct {
			Mounts []struct {
				Type   string `json:"type"`
				Name   string `json:"name"`
				Source string `json:"source"`
				RW     bool   `json:"rw"`
			} `json:"mounts"`
		}
		if err := json.Unmarshal(m.Attrs, &attrs); err != nil {
			continue
		}
		for _, mt := range attrs.Mounts {
			if !mt.RW {
				continue
			}
			mounts = append(mounts, mount{volName: strings.ToLower(mt.Name), source: mt.Source})
		}
	}
	if len(mounts) == 0 {
		return 1, nil
	}

	confirmed, err := c.st.ListMappings(store.MappingFilter{ServiceID: serviceID, Statuses: []string{"confirmed"}})
	if err != nil {
		return 0, err
	}
	var paths []string
	for _, mp := range confirmed {
		if subj, err := mapping.ParseSubject(mp.Subject); err == nil {
			paths = append(paths, subj.Path)
		}
	}

	covered := 0
	for _, mt := range mounts {
		if mountCovered(mt.volName, mt.source, paths) {
			covered++
		}
	}
	return float64(covered) / float64(len(mounts)), nil
}

func mountCovered(volName, source string, mappedPaths []string) bool {
	for _, p := range mappedPaths {
		lower := strings.ToLower(p)
		if source != "" && (p == source || strings.HasPrefix(source, p+"/") || strings.HasPrefix(p, source+"/")) {
			return true
		}
		if volName != "" && (strings.Contains(lower, "/volumes/"+volName+"/") || strings.HasSuffix(lower, "/"+volName)) {
			return true
		}
	}
	return false
}
