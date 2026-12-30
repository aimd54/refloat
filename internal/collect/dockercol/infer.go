// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/secret"
)

// InferredEdge is a dependency candidate expressed in natural keys;
// the collector resolves them to entity ids at upsert time.
type InferredEdge struct {
	SrcNK       string
	DstNK       string
	Provenance  string
	Confidence  float64
	RuleID      string
	Explanation string
}

// inferDependencies runs on the RAW (pre-redaction) snapshot. Only
// hostnames may leave this function inside explanations, never values,
// and env vars with secret-looking names are skipped entirely so a
// password can never coincide its way into an explanation.
func inferDependencies(s *Snapshot) []InferredEdge {
	var out []InferredEdge

	// Name → container index: container names, compose service names,
	// and network aliases are all valid DNS names on user networks.
	type target struct{ idx int }
	names := map[string][]target{}
	addName := func(name string, idx int) {
		if name == "" {
			return
		}
		names[strings.ToLower(name)] = append(names[strings.ToLower(name)], target{idx})
	}
	for i, c := range s.Containers {
		addName(c.Name, i)
		addName(c.ComposeService, i)
		for _, n := range c.Networks {
			for _, a := range n.Aliases {
				addName(a, i)
			}
		}
	}

	networksOf := func(c ContainerInfo) map[string]bool {
		m := map[string]bool{}
		for _, n := range c.Networks {
			m[n.Name] = true
		}
		return m
	}

	seen := map[string]bool{}
	addEdge := func(e InferredEdge) {
		key := e.SrcNK + "|" + e.DstNK + "|" + e.RuleID
		if e.SrcNK == e.DstNK || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, e)
	}

	for i, c := range s.Containers {
		srcNets := networksOf(c)

		// Explicit: compose depends_on labels (an observed API fact).
		for _, dep := range c.ComposeDependsOn {
			for j, other := range s.Containers {
				if i == j || other.ComposeProject != c.ComposeProject || other.ComposeService != dep {
					continue
				}
				addEdge(InferredEdge{
					SrcNK:      nkContainer(s.EngineID, c),
					DstNK:      nkContainer(s.EngineID, other),
					Provenance: graph.ProvObserved,
					Confidence: 1.0,
					RuleID:     "docker.compose.depends_on",
					Explanation: fmt.Sprintf("compose project %q declares %s depends_on %s",
						c.ComposeProject, c.ComposeService, dep),
				})
			}
		}

		// Structural: an env value resolving to another container's DNS
		// name on a shared network (the structural source in the design
		// doc's "Entity graph and inference").
		for _, env := range c.Env {
			if secret.IsSensitiveName(env.Name) {
				continue
			}
			for _, cand := range extractHostCandidates(env.Value) {
				for _, tgt := range names[cand] {
					if tgt.idx == i {
						continue
					}
					other := s.Containers[tgt.idx]
					shared := false
					for _, n := range other.Networks {
						if srcNets[n.Name] {
							shared = true
							break
						}
					}
					sameProject := c.ComposeProject != "" && c.ComposeProject == other.ComposeProject
					if !shared && !sameProject {
						continue
					}
					addEdge(InferredEdge{
						SrcNK:      nkContainer(s.EngineID, c),
						DstNK:      nkContainer(s.EngineID, other),
						Provenance: graph.ProvInferred,
						Confidence: 0.9,
						RuleID:     "infer.env-hostname",
						Explanation: fmt.Sprintf("env %s of %s references host %q, which resolves to %s on a shared network",
							env.Name, displayName(c), cand, displayName(other)),
					})
				}
			}
		}
	}
	return out
}

func displayName(c ContainerInfo) string {
	if c.ComposeService != "" {
		return c.ComposeService
	}
	return c.Name
}

var (
	hostishRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{1,62}(:\d{1,5})?$`)
	stopwords = map[string]bool{
		"true": true, "false": true, "yes": true, "no": true,
		"on": true, "off": true, "localhost": true,
	}
)

// extractHostCandidates pulls possible hostnames out of an env value:
// the host part of any URL/DSN, or the bare value if it looks like a
// hostname (optionally with :port). Matching against actually-known
// container names is the real filter; this only reduces noise.
func extractHostCandidates(value string) []string {
	v := strings.TrimSpace(value)
	if v == "" {
		return nil
	}
	var candidates []string
	if strings.Contains(v, "://") {
		if u, err := url.Parse(v); err == nil && u.Hostname() != "" {
			candidates = append(candidates, u.Hostname())
		}
	} else if hostishRe.MatchString(v) {
		host := v
		if idx := strings.LastIndex(host, ":"); idx > 0 {
			host = host[:idx]
		}
		candidates = append(candidates, host)
	}
	var out []string
	for _, c := range candidates {
		c = strings.ToLower(c)
		if !stopwords[c] {
			out = append(out, c)
		}
	}
	return out
}
