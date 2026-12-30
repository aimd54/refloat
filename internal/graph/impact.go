// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"fmt"

	"github.com/aimd54/refloat/internal/store"
)

// Impact answers "what breaks if this dies": every entity that transitively
// depends on the root, via reverse reachability over dependency-kind edges.
type Impact struct {
	Root     store.Entity              `json:"root"`
	Affected []store.Entity            `json:"affected"`
	ByKind   map[string][]store.Entity `json:"by_kind"`
	Count    int                       `json:"count"`
}

func (g *Service) Impact(rootID string) (*Impact, error) {
	root, err := g.st.EntityByID(rootID)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, fmt.Errorf("entity %s not found", rootID)
	}

	edges, err := g.st.ListEdges(store.EdgeFilter{})
	if err != nil {
		return nil, err
	}
	// reverse adjacency: dst -> srcs, over dependency semantics only
	rev := make(map[string][]string)
	for _, e := range edges {
		if dependencyEdges[e.Kind] {
			rev[e.Dst] = append(rev[e.Dst], e.Src)
		}
	}

	seen := map[string]bool{root.ID: true}
	queue := []string{root.ID}
	var affectedIDs []string
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, dependent := range rev[cur] {
			if !seen[dependent] {
				seen[dependent] = true
				affectedIDs = append(affectedIDs, dependent)
				queue = append(queue, dependent)
			}
		}
	}

	imp := &Impact{Root: *root, ByKind: map[string][]store.Entity{}, Count: len(affectedIDs)}
	for _, id := range affectedIDs {
		e, err := g.st.EntityByID(id)
		if err != nil {
			return nil, err
		}
		if e == nil || e.DeletedAt != nil {
			continue
		}
		imp.Affected = append(imp.Affected, *e)
		imp.ByKind[e.Kind] = append(imp.ByKind[e.Kind], *e)
	}
	imp.Count = len(imp.Affected)
	return imp, nil
}
