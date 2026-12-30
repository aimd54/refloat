// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package secret

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadOrCreateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "age.key")

	box1, created, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !created {
		t.Fatal("expected created=true on first call")
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key file permissions = %o; want 600", perm)
	}

	ct, err := box1.Encrypt([]byte("restic-password"))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}

	box2, created, err := LoadOrCreate(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if created {
		t.Fatal("expected created=false on reload")
	}
	if box1.Recipient() != box2.Recipient() {
		t.Fatalf("recipient changed across reload: %s != %s", box1.Recipient(), box2.Recipient())
	}

	pt, err := box2.Decrypt(ct)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if string(pt) != "restic-password" {
		t.Fatalf("round trip = %q", pt)
	}
}

func TestLoadRejectsGarbageFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "age.key")
	if err := os.WriteFile(path, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadOrCreate(path); err == nil {
		t.Fatal("expected error for key file without AGE-SECRET-KEY line")
	}
}
