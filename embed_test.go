// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package refloat

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// TestOpenAPISpecParses checks the embedded contract is valid YAML with
// an OpenAPI version and a non-empty path list.
func TestOpenAPISpecParses(t *testing.T) {
	var spec struct {
		OpenAPI string         `yaml:"openapi"`
		Paths   map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(OpenAPISpec, &spec); err != nil {
		t.Fatalf("openapi.yaml: %v", err)
	}
	if spec.OpenAPI == "" || len(spec.Paths) == 0 {
		t.Fatalf("openapi.yaml: version %q, %d paths", spec.OpenAPI, len(spec.Paths))
	}
}
