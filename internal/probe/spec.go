// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package probe implements the AppProbe spec (design doc, "Probe
// library"): community- contributed application knowledge: how to
// match an app, what it requires, and how to verify a restored copy
// actually works. The spec library is the project's primary public
// extension surface.
package probe

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	APIVersion = "probes.refloat.io/v1alpha1"
	KindProbe  = "AppProbe"
)

type Spec struct {
	APIVersion string `yaml:"apiVersion" json:"apiVersion"`
	Kind       string `yaml:"kind" json:"kind"`
	Metadata   struct {
		Name string `yaml:"name" json:"name"`
	} `yaml:"metadata" json:"metadata"`
	Match struct {
		Images              []string `yaml:"images" json:"images,omitempty"`
		ComposeServiceHints []string `yaml:"compose_service_hints" json:"compose_service_hints,omitempty"`
	} `yaml:"match" json:"match"`
	Requires []string     `yaml:"requires" json:"requires,omitempty"`
	Volumes  []VolumeRole `yaml:"volumes" json:"volumes,omitempty"`
	Restore  struct {
		Order []string    `yaml:"order" json:"order,omitempty"`
		Ready *ReadyCheck `yaml:"ready" json:"ready,omitempty"`
	} `yaml:"restore" json:"restore"`
	Checks  []Check `yaml:"checks" json:"checks,omitempty"`
	Success string  `yaml:"success" json:"success,omitempty"`
}

type VolumeRole struct {
	Role       string   `yaml:"role" json:"role"`
	MountHints []string `yaml:"mount_hints" json:"mount_hints,omitempty"`
}

type ReadyCheck struct {
	HTTP *HTTPCheck `yaml:"http" json:"http,omitempty"`
	TCP  *TCPCheck  `yaml:"tcp" json:"tcp,omitempty"`
}

type Check struct {
	Name string     `yaml:"name" json:"name"`
	SQL  *SQLCheck  `yaml:"sql" json:"sql,omitempty"`
	HTTP *HTTPCheck `yaml:"http" json:"http,omitempty"`
	TCP  *TCPCheck  `yaml:"tcp" json:"tcp,omitempty"`
}

type HTTPCheck struct {
	Path         string `yaml:"path" json:"path"`
	ExpectStatus int    `yaml:"expect_status" json:"expect_status"`
	Timeout      string `yaml:"timeout" json:"timeout,omitempty"`
}

type SQLCheck struct {
	Engine string `yaml:"engine" json:"engine"`
	Query  string `yaml:"query" json:"query"`
	Expect string `yaml:"expect" json:"expect"`
}

type TCPCheck struct {
	Port int `yaml:"port" json:"port"`
}

// Parse decodes and validates one AppProbe document.
func Parse(raw []byte) (*Spec, error) {
	var s Spec
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("yaml: %w", err)
	}
	if s.APIVersion != APIVersion {
		return nil, fmt.Errorf("apiVersion %q; want %q", s.APIVersion, APIVersion)
	}
	if s.Kind != KindProbe {
		return nil, fmt.Errorf("kind %q; want %q", s.Kind, KindProbe)
	}
	if s.Metadata.Name == "" {
		return nil, fmt.Errorf("metadata.name is required")
	}
	if len(s.Match.Images) == 0 && len(s.Match.ComposeServiceHints) == 0 {
		return nil, fmt.Errorf("spec %s: at least one matcher (images or compose_service_hints) is required", s.Metadata.Name)
	}
	for i, c := range s.Checks {
		n := 0
		for _, present := range []bool{c.SQL != nil, c.HTTP != nil, c.TCP != nil} {
			if present {
				n++
			}
		}
		if n != 1 {
			return nil, fmt.Errorf("spec %s: check %d must have exactly one of sql, http, tcp", s.Metadata.Name, i)
		}
		if c.Name == "" {
			return nil, fmt.Errorf("spec %s: check %d has no name", s.Metadata.Name, i)
		}
		if c.SQL != nil {
			if c.SQL.Engine != "postgres" {
				return nil, fmt.Errorf("spec %s: check %q: sql engine %q unsupported in v0.1 (postgres only)", s.Metadata.Name, c.Name, c.SQL.Engine)
			}
			if _, _, err := parseExpect(c.SQL.Expect); err != nil {
				return nil, fmt.Errorf("spec %s: check %q: %w", s.Metadata.Name, c.Name, err)
			}
		}
	}
	if s.Success == "" {
		s.Success = "all"
	}
	if s.Success != "all" && s.Success != "any" {
		return nil, fmt.Errorf("spec %s: success must be all or any", s.Metadata.Name)
	}
	return &s, nil
}

var expectRe = regexp.MustCompile(`^\s*(>=|<=|==|>|<|=)?\s*(-?\d+)\s*$`)

func parseExpect(expect string) (op string, n int64, err error) {
	m := expectRe.FindStringSubmatch(expect)
	if m == nil {
		return "", 0, fmt.Errorf("expect %q: want an optional comparator and an integer, e.g. \"> 0\"", expect)
	}
	op = m[1]
	if op == "" || op == "=" {
		op = "=="
	}
	n, err = strconv.ParseInt(m[2], 10, 64)
	return op, n, err
}

// EvalExpect evaluates a check expectation ("> 0", ">= 10", "42")
// against a measured value.
func EvalExpect(expect string, value int64) (bool, error) {
	op, n, err := parseExpect(expect)
	if err != nil {
		return false, err
	}
	switch op {
	case ">":
		return value > n, nil
	case ">=":
		return value >= n, nil
	case "<":
		return value < n, nil
	case "<=":
		return value <= n, nil
	default:
		return value == n, nil
	}
}

// MatchesContainer reports whether this spec matches a container by
// image reference or compose service name.
func (s *Spec) MatchesContainer(image, composeService string) bool {
	for _, hint := range s.Match.ComposeServiceHints {
		if strings.EqualFold(hint, composeService) && composeService != "" {
			return true
		}
	}
	for _, pattern := range s.Match.Images {
		if globMatch(pattern, image) {
			return true
		}
	}
	return false
}

// globMatch supports the spec's image patterns: literal text with '*'
// wildcards ("ghcr.io/immich-app/immich-server*"). Matching ignores a
// trailing ":tag" or "@digest" when the pattern has no wildcard.
func globMatch(pattern, value string) bool {
	if !strings.Contains(pattern, "*") {
		base := value
		if i := strings.IndexAny(base, "@"); i >= 0 {
			base = base[:i]
		}
		if i := strings.LastIndex(base, ":"); i > strings.LastIndex(base, "/") {
			base = base[:i]
		}
		return pattern == base || pattern == value
	}
	parts := strings.Split(pattern, "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	re, err := regexp.Compile("^" + strings.Join(parts, ".*") + "$")
	if err != nil {
		return false
	}
	return re.MatchString(value)
}
