// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package mapping

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

const (
	suggestThreshold     = 0.5
	autoConfirmThreshold = 0.95
	// autoConfirmGap: a runner-up this close means genuine ambiguity:
	// park it in triage instead of auto-confirming.
	autoConfirmGap = 0.1
)

type candidate struct {
	score     float64
	rationale string
}

// suggest scores every (service, snapshot path) pair and either
// auto-confirms unambiguous matches (as inferred: the UI still shows
// the provenance) or queues them for triage.
func (m *Mapper) suggest() error {
	services, err := m.serviceFacts()
	if err != nil {
		return err
	}
	paths, err := m.snapshotPaths()
	if err != nil {
		return err
	}

	for _, p := range paths {
		best := map[string]candidate{} // service id → best candidate
		for _, svc := range services {
			if c, ok := scorePath(svc, p); ok {
				if prev, exists := best[svc.svc.ID]; !exists || c.score > prev.score {
					best[svc.svc.ID] = c
				}
			}
		}
		// Rank to decide auto-confirmation.
		var top, second candidate
		var topSvc string
		for svcID, c := range best {
			if c.score > top.score {
				second = top
				top, topSvc = c, svcID
			} else if c.score > second.score {
				second = c
			}
		}
		for svcID, c := range best {
			if c.score < suggestThreshold {
				continue
			}
			auto := svcID == topSvc &&
				top.score >= autoConfirmThreshold &&
				second.score < top.score-autoConfirmGap
			subject := Subject{RepoID: p.repoID, Path: p.path}.String()
			if _, err := m.st.UpsertMappingSuggestion(svcID, "backup_path", subject, c.score, c.rationale, auto); err != nil {
				return err
			}
		}
	}
	return nil
}

// serviceFacts gathers, per service, everything a path can match against.
type svcFacts struct {
	svc         store.Service
	names       map[string]bool // service name, container names, compose service names
	bindSources []string
	volumeNames []string
}

func (m *Mapper) serviceFacts() ([]svcFacts, error) {
	services, err := m.st.ListServices()
	if err != nil {
		return nil, err
	}
	var out []svcFacts
	for _, svc := range services {
		f := svcFacts{svc: svc, names: map[string]bool{strings.ToLower(svc.Name): true}}
		members, err := m.st.ServiceMembers(svc.ID)
		if err != nil {
			return nil, err
		}
		for _, member := range members {
			var attrs struct {
				Name           string `json:"name"`
				ComposeService string `json:"compose_service"`
				Mounts         []struct {
					Type   string `json:"type"`
					Name   string `json:"name"`
					Source string `json:"source"`
				} `json:"mounts"`
			}
			if err := json.Unmarshal(member.Attrs, &attrs); err != nil {
				continue
			}
			if attrs.Name != "" {
				f.names[strings.ToLower(attrs.Name)] = true
			}
			if attrs.ComposeService != "" {
				f.names[strings.ToLower(attrs.ComposeService)] = true
			}
			for _, mount := range attrs.Mounts {
				switch mount.Type {
				case "bind":
					f.bindSources = append(f.bindSources, mount.Source)
				case "volume":
					if mount.Name != "" {
						f.volumeNames = append(f.volumeNames, strings.ToLower(mount.Name))
					}
				}
			}
		}
		out = append(out, f)
	}
	return out, nil
}

type pathFact struct {
	repoID string
	path   string
	tags   map[string]bool
}

// snapshotPaths collects the distinct paths present in recent snapshots,
// per repo, with the tags seen on them.
func (m *Mapper) snapshotPaths() ([]pathFact, error) {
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
	facts := map[string]*pathFact{} // repoID + \x00 + path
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
			Paths []string `json:"paths"`
			Tags  []string `json:"tags"`
		}
		if err := json.Unmarshal(snap.Attrs, &attrs); err != nil {
			continue
		}
		for _, p := range attrs.Paths {
			key := repoID + "\x00" + p
			if facts[key] == nil {
				facts[key] = &pathFact{repoID: repoID, path: p, tags: map[string]bool{}}
			}
			for _, tag := range attrs.Tags {
				facts[key].tags[strings.ToLower(tag)] = true
			}
		}
	}
	out := make([]pathFact, 0, len(facts))
	for _, f := range facts {
		out = append(out, *f)
	}
	return out, nil
}

// snapshotRepoKey extracts the repository's key, "<kind>/<uri>", from a
// BackupSnapshot natural key of the form "<kind>/<uri>@<snapshot-id>".
func snapshotRepoKey(naturalKey string) (string, bool) {
	kind, _, ok := strings.Cut(naturalKey, "/")
	if !ok || !backup.Known(kind) {
		return "", false
	}
	idx := strings.LastIndex(naturalKey, "@")
	if idx <= len(kind)+1 {
		return "", false
	}
	return naturalKey[:idx], true
}

// repoKey is a repository's key, matching snapshotRepoKey.
func repoKey(r store.BackupRepo) string {
	kind := r.Kind
	if kind == "" {
		kind = backup.KindRestic
	}
	return kind + "/" + r.URI
}

// scorePath applies the heuristic rules in decreasing strength and
// returns the best match with a human-readable rationale: the triage
// queue shows the why, never just a number.
func scorePath(f svcFacts, p pathFact) (candidate, bool) {
	segments := map[string]bool{}
	for _, seg := range strings.Split(strings.ToLower(p.path), "/") {
		if seg != "" {
			segments[seg] = true
		}
	}

	// Rule 1: exact bind-mount source match.
	for _, bind := range f.bindSources {
		if p.path == bind {
			return candidate{0.98, fmt.Sprintf("path is exactly the bind mount %q of service %s", bind, f.svc.Name)}, true
		}
	}
	// Rule 2: snapshot path inside a docker volume belonging to the service.
	for _, vol := range f.volumeNames {
		if strings.Contains(strings.ToLower(p.path), "/volumes/"+vol+"/") || segments[vol] {
			return candidate{0.95, fmt.Sprintf("path references the volume %q mounted by service %s", vol, f.svc.Name)}, true
		}
	}
	// Rule 3: snapshot tag equals a service name.
	for name := range f.names {
		if p.tags[name] {
			return candidate{0.95, fmt.Sprintf("snapshots of this path are tagged %q", name)}, true
		}
	}
	// Rule 4: a path segment equals a service/container name.
	for name := range f.names {
		if segments[name] {
			return candidate{0.85, fmt.Sprintf("path contains %q as a directory segment", name)}, true
		}
	}
	// Rule 5: weak token overlap (name appears somewhere in the path).
	for name := range f.names {
		if len(name) >= 4 && strings.Contains(strings.ToLower(p.path), name) {
			return candidate{0.6, fmt.Sprintf("path mentions %q", name)}, true
		}
	}
	return candidate{}, false
}
