// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/store"
)

// OutsideContainer is a container of another compose project (or of none)
// that the rehearsed project needs, or may need when Uncertain. It is
// never restored: only the coverage of its mounts is checked.
type OutsideContainer struct {
	Name      string         `json:"name"`                // project/service, or the container name
	Reason    string         `json:"reason"`              // why it is listed; the container is the subject
	NeededBy  string         `json:"needed_by,omitempty"` // project member; "" when named with --needs
	Uncertain bool           `json:"uncertain"`
	Mounts    []OutsideMount `json:"mounts"` // empty when uncertain
}

// OutsideMount is one mount of an OutsideContainer and the backed-up path
// that holds it ("" when no snapshot covers it).
type OutsideMount struct {
	Dest    string `json:"dest"`
	Source  string `json:"source"`
	Covered bool   `json:"covered"`
	Path    string `json:"path,omitempty"`
}

// outsideResult is what the engine shows around the project. NotChecked
// counts the running containers that share a network with it and are not
// in Containers.
type outsideResult struct {
	Containers []OutsideContainer
	NotChecked int
}

// engineContainer is an observed container with its networks by name.
type engineContainer struct {
	id string

	ContainerName  string            `json:"name"`
	Image          string            `json:"image"`
	State          string            `json:"state"`
	Labels         map[string]string `json:"labels"`
	ComposeProject string            `json:"compose_project"`
	ComposeService string            `json:"compose_service"`
	Mounts         []struct {
		Type        string `json:"type"`
		Source      string `json:"source"`
		Destination string `json:"destination"`
	} `json:"mounts"`
	Ports []struct {
		Proto         string `json:"proto"`
		ContainerPort int    `json:"container_port"`
		HostPort      int    `json:"host_port"`
		Random        bool   `json:"random"`
	} `json:"ports"`

	networks map[string]bool
}

// name is how the report names a project member.
func (c *engineContainer) name() string { return cmp.Or(c.ComposeService, c.ContainerName) }

// ref names a container outside the project; --needs accepts it.
func (c *engineContainer) ref() string {
	if c.ComposeProject != "" && c.ComposeService != "" {
		return c.ComposeProject + "/" + c.ComposeService
	}
	return c.ContainerName
}

func (c *engineContainer) stopped() bool {
	return c.State == "created" || c.State == "exited" || c.State == "dead"
}

// sharedNetwork returns the first user-defined network both containers
// are attached to, or "".
func (c *engineContainer) sharedNetwork(o *engineContainer) string {
	for _, n := range slices.Sorted(maps.Keys(c.networks)) {
		if o.networks[n] && n != "host" && n != "none" && n != "bridge" {
			return n
		}
	}
	return ""
}

// imageName is the last element of the image reference, without its tag
// or digest: "proxy" for "registry.internal/team/proxy:2".
func (c *engineContainer) imageName() string {
	ref, _, _ := strings.Cut(c.Image, "@")
	base, _, _ := strings.Cut(path.Base(ref), ":")
	return strings.ToLower(base)
}

// frontPort returns the published web port of a reverse proxy: host port
// 80 or 443, or container port 443 on any host port.
func (c *engineContainer) frontPort() string {
	for _, p := range c.Ports {
		switch {
		case p.Proto != "tcp" || p.HostPort == 0:
		case p.HostPort == 80 || p.HostPort == 443:
			return fmt.Sprintf("port %d", p.HostPort)
		case p.ContainerPort == 443:
			return fmt.Sprintf("container port 443 as port %d", p.HostPort)
		}
	}
	return ""
}

func (c *engineContainer) publishesPort() bool {
	for _, p := range c.Ports {
		if p.HostPort > 0 || p.Random {
			return true
		}
	}
	return false
}

// proxyLabels returns the proxy whose routing labels c carries: traefik,
// caddy or "".
func (c *engineContainer) proxyLabels() string {
	found := ""
	for key := range c.Labels {
		key = strings.ToLower(key)
		switch {
		case strings.HasPrefix(key, "traefik.") && !strings.EqualFold(c.Labels["traefik.enable"], "false"):
			return "traefik"
		case key == "caddy" || strings.HasPrefix(key, "caddy.") || strings.HasPrefix(key, "caddy_"):
			found = "caddy"
		}
	}
	return found
}

// proxyImages are the image names recognised as reverse proxies when a
// container runs on the host network.
var proxyImages = []string{"traefik", "caddy", "nginx", "haproxy"}

// findOutside reads the observed engine and picks the containers the
// project needs from other projects, plus the ones named in needs.
func findOutside(ws *workspace, members []store.Entity, needs []string) (outsideResult, error) {
	entities, err := ws.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindContainer, graph.KindNetwork}})
	if err != nil {
		return outsideResult{}, err
	}
	edges, err := ws.g.Edges(store.EdgeFilter{})
	if err != nil {
		return outsideResult{}, err
	}
	return detectOutside(entities, edges, members, needs)
}

// detectOutside is findOutside without the store.
func detectOutside(entities []store.Entity, edges []store.Edge, members []store.Entity, needs []string) (outsideResult, error) {
	isMember := map[string]bool{}
	for _, m := range members {
		isMember[m.ID] = true
	}
	byID := map[string]*engineContainer{}
	networkName := map[string]string{}
	var inside, outside []*engineContainer
	for _, e := range entities {
		if e.Kind == graph.KindNetwork {
			_, networkName[e.ID], _ = strings.Cut(e.NaturalKey, "/network/")
			continue
		}
		c := &engineContainer{id: e.ID, networks: map[string]bool{}}
		if e.Kind != graph.KindContainer || json.Unmarshal(e.Attrs, c) != nil {
			continue
		}
		byID[e.ID] = c
		if isMember[e.ID] {
			inside = append(inside, c)
		} else {
			outside = append(outside, c)
		}
	}
	named := map[[2]string]bool{} // member id, id of the container its environment names
	for _, e := range edges {
		switch src := byID[e.Src]; {
		case src == nil:
		case e.Kind == graph.EdgeAttachedTo && networkName[e.Dst] != "":
			src.networks[networkName[e.Dst]] = true
		case e.Kind == graph.EdgeDependsOn && e.RuleID == "infer.env-hostname":
			named[[2]string{e.Src, e.Dst}] = true
		}
	}
	order := func(a, b *engineContainer) int {
		return cmp.Or(strings.Compare(a.ref(), b.ref()), strings.Compare(a.ContainerName, b.ContainerName))
	}
	slices.SortFunc(inside, order)
	slices.SortFunc(outside, order)

	res := outsideResult{Containers: []OutsideContainer{}}
	matched := map[string]bool{}
	for _, c := range outside {
		var found OutsideContainer
		ok := false
		for _, n := range needs {
			if n == c.ContainerName || n == c.ref() {
				matched[n], ok = true, true
				found = OutsideContainer{Reason: "named with --needs"}
			}
		}
		if !ok && c.stopped() {
			continue
		}
		if !ok {
			found, ok = evidence(c, inside, named)
		}
		if !ok {
			if slices.ContainsFunc(inside, func(m *engineContainer) bool { return m.sharedNetwork(c) != "" }) {
				res.NotChecked++
			}
			continue
		}
		found.Name, found.Mounts = c.ref(), []OutsideMount{}
		if !found.Uncertain {
			for _, m := range c.Mounts {
				if (m.Type == "volume" || m.Type == "bind") && !closure.HostSystemPath(m.Source) {
					found.Mounts = append(found.Mounts, OutsideMount{Dest: m.Destination, Source: m.Source})
				}
			}
		}
		res.add(found)
	}
	for _, n := range needs {
		if !matched[n] {
			return outsideResult{}, fmt.Errorf("--needs %s: no container outside the project has that name "+
				"(want a container name, or project/service)", n)
		}
	}
	return res, nil
}

// add appends found, or merges its mounts into the entry of another
// replica of the same service.
func (r *outsideResult) add(found OutsideContainer) {
	i := slices.IndexFunc(r.Containers, func(o OutsideContainer) bool { return o.Name == found.Name })
	if i < 0 {
		r.Containers = append(r.Containers, found)
		return
	}
	prev := &r.Containers[i]
	if prev.Uncertain && !found.Uncertain {
		*prev = found
		return
	}
	for _, m := range found.Mounts {
		if !slices.Contains(prev.Mounts, m) {
			prev.Mounts = append(prev.Mounts, m)
		}
	}
}

// evidence decides whether the project needs c. Sharing a network is not
// enough: a member's environment names c, its labels address c as a
// proxy, or c publishes a web port on the shared network. The reasons hold
// names and ports only, never a label or environment value.
func evidence(c *engineContainer, inside []*engineContainer, named map[[2]string]bool) (OutsideContainer, bool) {
	onHost := c.networks["host"]
	var ambiguous *engineContainer
	for _, m := range inside {
		if !named[[2]string{m.id, c.id}] || m.sharedNetwork(c) == "" {
			continue
		}
		// The same name inside the project is what the member means.
		if slices.ContainsFunc(inside, func(own *engineContainer) bool {
			return own.name() == c.name() && (own == m || named[[2]string{m.id, own.id}])
		}) {
			ambiguous = cmp.Or(ambiguous, m)
			continue
		}
		return OutsideContainer{NeededBy: m.name(), Reason: "named in the environment of " + m.name()}, true
	}
	for _, m := range inside {
		if proxy := m.proxyLabels(); proxy != "" && strings.Contains(c.imageName(), proxy) && (onHost || m.sharedNetwork(c) != "") {
			return OutsideContainer{NeededBy: m.name(), Reason: fmt.Sprintf("%s has %s labels", m.name(), proxy)}, true
		}
	}
	if port := c.frontPort(); port != "" {
		for _, m := range inside {
			if n := m.sharedNetwork(c); n != "" {
				return OutsideContainer{NeededBy: m.name(),
					Reason: fmt.Sprintf("publishes %s on network %s, which %s uses", port, n, m.name())}, true
			}
		}
	}
	if ambiguous != nil {
		return OutsideContainer{NeededBy: ambiguous.name(), Uncertain: true,
			Reason: fmt.Sprintf("may be what the environment of %s names, though this project has its own %s", ambiguous.name(), c.name())}, true
	}
	if onHost && slices.ContainsFunc(proxyImages, func(p string) bool { return strings.Contains(c.imageName(), p) }) {
		for _, m := range inside {
			if m.publishesPort() {
				return OutsideContainer{NeededBy: m.name(), Uncertain: true,
					Reason: "runs on the host network and may be the proxy in front of " + m.name()}, true
			}
		}
	}
	return OutsideContainer{}, false
}

// coverOutside fills in which mounts a snapshot path holds. It confirms no
// mapping: L4 restores and searches for dumps in every confirmed one.
func coverOutside(ws *workspace, containers []OutsideContainer, log *slog.Logger) error {
	candidates, err := mapping.New(ws.st, ws.g, log).SnapshotSubjects()
	if err != nil {
		return err
	}
	for i := range containers {
		for j := range containers[i].Mounts {
			m := &containers[i].Mounts[j]
			if subj, ok := drill.CoveringSubject(m.Source, candidates); ok {
				m.Covered, m.Path = true, subj.Path
			}
		}
	}
	return nil
}

// closureOutside hands the containers to the closure report.
func closureOutside(containers []OutsideContainer) []closure.Outside {
	out := make([]closure.Outside, 0, len(containers))
	for _, c := range containers {
		o := closure.Outside{Name: c.Name, Reason: c.Reason, NeededBy: c.NeededBy, Uncertain: c.Uncertain}
		for _, m := range c.Mounts {
			if !m.Covered {
				o.Unbacked = append(o.Unbacked, closure.Mount{Container: c.Name, Dest: m.Dest, Source: m.Source})
			}
		}
		out = append(out, o)
	}
	return out
}
