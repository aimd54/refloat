// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package probe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedLibraryLoads(t *testing.T) {
	lib, err := LoadLibrary("")
	if err != nil {
		t.Fatalf("load embedded: %v", err)
	}
	names := lib.Names()
	for _, want := range []string{"immich", "paperless-ngx", "vaultwarden"} {
		found := false
		for _, n := range names {
			if n == want {
				found = true
			}
		}
		if !found {
			t.Errorf("embedded library missing %s (have %v)", want, names)
		}
	}
}

func TestUserOverrideWins(t *testing.T) {
	dir := t.TempDir()
	override := `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata:
  name: immich
match:
  images: ["custom/immich*"]
checks:
  - name: custom
    http: { path: /custom, expect_status: 200 }
`
	if err := os.WriteFile(filepath.Join(dir, "immich.yaml"), []byte(override), 0o644); err != nil {
		t.Fatal(err)
	}
	lib, err := LoadLibrary(dir)
	if err != nil {
		t.Fatal(err)
	}
	spec := lib.Get("immich")
	if spec == nil || len(spec.Match.Images) != 1 || spec.Match.Images[0] != "custom/immich*" {
		t.Fatalf("user override did not replace embedded spec: %+v", spec)
	}
}

func TestParseRejectsBadSpecs(t *testing.T) {
	bad := map[string]string{
		"wrong apiVersion": `apiVersion: v1
kind: AppProbe
metadata: {name: x}
match: {images: ["a*"]}`,
		"no matcher": `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata: {name: x}`,
		"two check types": `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata: {name: x}
match: {images: ["a*"]}
checks:
  - name: dual
    http: {path: /, expect_status: 200}
    tcp: {port: 80}`,
		"bad expect": `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata: {name: x}
match: {images: ["a*"]}
checks:
  - name: q
    sql: {engine: postgres, query: "SELECT 1", expect: "lots"}`,
		"non-postgres sql": `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata: {name: x}
match: {images: ["a*"]}
checks:
  - name: q
    sql: {engine: mysql, query: "SELECT 1", expect: "> 0"}`,
	}
	for label, doc := range bad {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: expected parse error", label)
		}
	}
}

func TestMatching(t *testing.T) {
	lib, err := LoadLibrary("")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		image, service, want string
	}{
		{"ghcr.io/immich-app/immich-server:v1.99", "", "immich"},
		{"ghcr.io/immich-app/immich-server@sha256:abc", "", "immich"},
		{"vaultwarden/server:1.32", "", "vaultwarden"},
		{"ghcr.io/paperless-ngx/paperless-ngx:2.14", "", "paperless-ngx"},
		{"some/random:latest", "immich-server", "immich"}, // hint match
		{"some/random:latest", "", ""},
	}
	for _, c := range cases {
		got := ""
		if spec := lib.MatchContainer(c.image, c.service); spec != nil {
			got = spec.Metadata.Name
		}
		if got != c.want {
			t.Errorf("MatchContainer(%s, %s) = %q; want %q", c.image, c.service, got, c.want)
		}
	}
}

func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pattern, value string
		want           bool
	}{
		{"ghcr.io/immich-app/immich-server*", "ghcr.io/immich-app/immich-server:v1.99", true},
		{"ghcr.io/immich-app/immich-server*", "ghcr.io/immich-app/immich-machine-learning:v1.99", false},
		{"postgres", "postgres:16", true}, // tag ignored for literal patterns
		{"postgres", "postgres@sha256:abc", true},
		{"postgres", "mypostgres:16", false},
		{"*/vaultwarden*", "ghcr.io/dani-garcia/vaultwarden:1.32", true},
	}
	for _, c := range cases {
		if got := globMatch(c.pattern, c.value); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v; want %v", c.pattern, c.value, got, c.want)
		}
	}
}

func TestEvalExpect(t *testing.T) {
	cases := []struct {
		expect string
		value  int64
		want   bool
	}{
		{"> 0", 1, true},
		{"> 0", 0, false},
		{">= 10", 10, true},
		{"42", 42, true},
		{"== 42", 41, false},
		{"< 5", 3, true},
	}
	for _, c := range cases {
		got, err := EvalExpect(c.expect, c.value)
		if err != nil {
			t.Errorf("EvalExpect(%q): %v", c.expect, err)
			continue
		}
		if got != c.want {
			t.Errorf("EvalExpect(%q, %d) = %v; want %v", c.expect, c.value, got, c.want)
		}
	}
	if _, err := EvalExpect("garbage", 0); err == nil {
		t.Error("expected error for garbage expectation")
	}
}

func TestBuildFallback(t *testing.T) {
	withHC := BuildFallback([]byte(`{"has_healthcheck": true, "ports": [{"container_port": 8080}]}`))
	if !withHC.UseHealthcheck {
		t.Error("healthcheck container should use its own healthcheck")
	}
	noHC := BuildFallback([]byte(`{"has_healthcheck": false, "ports": [{"container_port": 9000}, {"container_port": 80}]}`))
	if noHC.UseHealthcheck || noHC.Port != 80 {
		t.Errorf("fallback = %+v; want lowest port 80", noHC)
	}
	bare := BuildFallback([]byte(`{}`))
	if bare.UseHealthcheck || bare.Port != 0 {
		t.Errorf("bare fallback = %+v; want empty", bare)
	}
}

func TestSpecYAMLRoundTrip(t *testing.T) {
	lib, err := LoadLibrary("")
	if err != nil {
		t.Fatal(err)
	}
	immich := lib.Get("immich")
	if immich == nil {
		t.Fatal("immich spec missing")
	}
	if len(immich.Requires) != 2 || immich.Requires[0] != "postgres" {
		t.Errorf("requires = %v", immich.Requires)
	}
	if immich.Restore.Ready == nil || immich.Restore.Ready.HTTP == nil ||
		!strings.HasPrefix(immich.Restore.Ready.HTTP.Path, "/api/") {
		t.Errorf("ready check = %+v", immich.Restore.Ready)
	}
	if immich.Success != "all" {
		t.Errorf("success = %q", immich.Success)
	}
}
