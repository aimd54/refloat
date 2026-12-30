// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package mapping

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/store"
)

// applyProbeRequires materializes the heuristic inference source in the design
// doc's "Entity graph and inference":
// image-based conventions from the probe library. A spec's `requires`
// list becomes low-confidence DEPENDS_ON edges toward plausible
// providers in the same compose project.
func (m *Mapper) applyProbeRequires(ts string) error {
	if m.probes == nil {
		return nil
	}
	containers, err := m.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindContainer}})
	if err != nil {
		return err
	}

	type ctInfo struct {
		entity  store.Entity
		image   string
		service string
		project string
	}
	var infos []ctInfo
	byProject := map[string][]int{}
	for _, ct := range containers {
		var attrs struct {
			Image          string `json:"image"`
			ComposeProject string `json:"compose_project"`
			ComposeService string `json:"compose_service"`
		}
		if err := json.Unmarshal(ct.Attrs, &attrs); err != nil {
			continue
		}
		infos = append(infos, ctInfo{entity: ct, image: attrs.Image, service: attrs.ComposeService, project: attrs.ComposeProject})
		if attrs.ComposeProject != "" {
			byProject[attrs.ComposeProject] = append(byProject[attrs.ComposeProject], len(infos)-1)
		}
	}

	for i, ct := range infos {
		spec := m.probes.MatchContainer(ct.image, ct.service)
		if spec == nil || ct.project == "" {
			continue
		}
		for _, req := range spec.Requires {
			for _, j := range byProject[ct.project] {
				if i == j {
					continue
				}
				other := infos[j]
				if !satisfiesRequirement(req, other.image, other.service) {
					continue
				}
				if err := m.g.UpsertEdge(ts, graph.EdgeInput{
					Src: ct.entity.ID, Dst: other.entity.ID,
					Kind: graph.EdgeDependsOn, Provenance: graph.ProvInferred,
					Source: "probe", Confidence: 0.6, RuleID: "probe.requires",
					Explanation: fmt.Sprintf("probe spec %q declares it requires %s; %s looks like a %s",
						spec.Metadata.Name, req, displayCt(other.service, other.image), req),
				}); err != nil {
					return err
				}
			}
		}
	}
	if _, _, err := m.g.Reconcile("probe", ts); err != nil {
		return err
	}
	return nil
}

// satisfiesRequirement matches a generic requirement ("postgres",
// "redis") against a container's compose service name or image.
func satisfiesRequirement(req, image, service string) bool {
	req = strings.ToLower(req)
	if strings.Contains(strings.ToLower(service), req) {
		return true
	}
	return strings.Contains(strings.ToLower(image), req)
}

func displayCt(service, image string) string {
	if service != "" {
		return service
	}
	return image
}
