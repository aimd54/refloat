// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveBinarySkipsUntrustedTools(t *testing.T) {
	dir := t.TempDir()
	tools := filepath.Join(dir, ".tools")
	if err := os.Mkdir(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(tools, "sometool")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("REFLOAT_SOMETOOL_BIN", "")
	t.Setenv("PATH", "")

	if got, err := ResolveBinary("sometool", "REFLOAT_SOMETOOL_BIN", ""); err != nil || got != bin {
		t.Fatalf("own .tools: ResolveBinary = %q, %v; want %s", got, err, bin)
	}
	if err := os.Chmod(tools, 0o777); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveBinary("sometool", "REFLOAT_SOMETOOL_BIN", ""); err == nil || got == bin {
		t.Fatalf("world-writable .tools: ResolveBinary = %q, %v; want not found", got, err)
	}
}
