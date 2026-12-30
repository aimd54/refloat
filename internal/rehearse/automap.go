// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"

	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

// MountCoverage is one mount of the project and the backed-up path L4
// restores into it ("" when no snapshot covers it).
type MountCoverage struct {
	Container string `json:"container"`
	Dest      string `json:"dest"`
	Source    string `json:"source"`
	Covered   bool   `json:"covered"`
	Path      string `json:"path,omitempty"`
}

// autoMap confirms exactly the mappings L4 will use: one per mount a
// snapshot path covers, decided by drill.CoveringSubject (the rule L4
// applies when it plans restores), plus one per --path. The resident
// service's name heuristics (mapping.scorePath) are not used: they
// are guesses parked for a human, and nobody triages a one-shot run.
func autoMap(ws *workspace, svc store.Service, members []store.Entity, extra []string, log *slog.Logger) ([]MountCoverage, error) {
	candidates, err := mapping.New(ws.st, ws.g, log).SnapshotSubjects()
	if err != nil {
		return nil, err
	}
	coverage, confirm, err := planMappings(members, candidates, extra)
	if err != nil {
		return nil, err
	}
	for _, subj := range confirm {
		if err := ws.st.CreateAssertedMapping(svc.ID, "backup_path", subj.String(), "confirmed by refloat rehearse"); err != nil {
			return nil, err
		}
	}
	return coverage, nil
}

// planMappings is autoMap without the store: which mounts are covered
// and which subjects to confirm.
func planMappings(members []store.Entity, candidates []mapping.Subject, extra []string) ([]MountCoverage, []mapping.Subject, error) {
	coverage := []MountCoverage{}
	var confirm []mapping.Subject
	seen := map[mapping.Subject]bool{}
	add := func(s mapping.Subject) {
		if !seen[s] {
			seen[s] = true
			confirm = append(confirm, s)
		}
	}
	for _, m := range members {
		var attrs struct {
			Name           string `json:"name"`
			ComposeService string `json:"compose_service"`
			Mounts         []struct {
				Type        string `json:"type"`
				Source      string `json:"source"`
				Destination string `json:"destination"`
			} `json:"mounts"`
		}
		if err := json.Unmarshal(m.Attrs, &attrs); err != nil {
			continue
		}
		name := attrs.ComposeService
		if name == "" {
			name = attrs.Name
		}
		for _, mnt := range attrs.Mounts {
			if mnt.Type != "volume" && mnt.Type != "bind" {
				continue
			}
			mc := MountCoverage{Container: name, Dest: mnt.Destination, Source: mnt.Source}
			if subj, ok := drill.CoveringSubject(mnt.Source, candidates); ok {
				mc.Covered, mc.Path = true, subj.Path
				add(subj)
			}
			coverage = append(coverage, mc)
		}
	}
	for _, p := range extra {
		subj, ok := drill.CoveringSubject(p, candidates)
		if !ok {
			return nil, nil, fmt.Errorf("--path %s: no snapshot in the given repositories contains it", p)
		}
		add(subj)
	}
	sort.Slice(coverage, func(i, j int) bool {
		if coverage[i].Container != coverage[j].Container {
			return coverage[i].Container < coverage[j].Container
		}
		return coverage[i].Dest < coverage[j].Dest
	})
	return coverage, confirm, nil
}
