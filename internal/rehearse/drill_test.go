// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDrillBudgets(t *testing.T) {
	if got := string(drillBudgets(Options{})); got != `{}` {
		t.Errorf("no flags: budgets = %s; want {} (the L4 defaults apply)", got)
	}
	got := string(drillBudgets(Options{MaxWallClock: 90 * time.Minute, MaxScratchGB: 500}))
	if want := `{"max_wall_clock":"1h30m0s","max_scratch_mb":512000}`; got != want {
		t.Errorf("budgets = %s; want %s", got, want)
	}
}

const labProbe = `apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata:
  name: lab-web
match:
  compose_service_hints: [web]
checks:
  - name: home
    http:
      path: /
      expect_status: 200
`

func TestLoadProbes(t *testing.T) {
	lib, err := loadProbes("")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lib.Names(), "immich") {
		t.Fatalf("built-in only: names %v; want the built-in immich spec", lib.Names())
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lab-web.yaml"), []byte(labProbe), 0o644); err != nil {
		t.Fatal(err)
	}
	lib, err = loadProbes(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(lib.Names(), "lab-web") || !slices.Contains(lib.Names(), "immich") {
		t.Fatalf("with --probes: names %v; want lab-web next to the built-in specs", lib.Names())
	}

	if _, err := loadProbes(filepath.Join(dir, "nope")); err == nil || !strings.Contains(err.Error(), "--probes") {
		t.Errorf("missing dir: err = %v; want a --probes error", err)
	}
	if _, err := loadProbes(filepath.Join(dir, "lab-web.yaml")); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Errorf("file: err = %v; want 'is not a directory'", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("kind: AppProbe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadProbes(dir); err == nil || !strings.Contains(err.Error(), "load probe specs") {
		t.Errorf("broken spec: err = %v; want 'load probe specs'", err)
	}
}
