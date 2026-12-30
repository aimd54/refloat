// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"path/filepath"
	"testing"
	"time"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestMigrateIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	s.Close()
}

func TestUsersAndSessions(t *testing.T) {
	s := openTest(t)

	n, err := s.CountUsers()
	if err != nil || n != 0 {
		t.Fatalf("count = %d, %v; want 0, nil", n, err)
	}

	u, err := s.CreateUser("admin", "hash")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if got, _ := s.UserByUsername("admin"); got == nil || got.ID != u.ID {
		t.Fatalf("UserByUsername = %+v; want id %s", got, u.ID)
	}
	if got, _ := s.UserByUsername("nobody"); got != nil {
		t.Fatalf("UserByUsername(nobody) = %+v; want nil", got)
	}

	now := time.Now()
	if err := s.CreateSession("th1", u.ID, now.Add(time.Hour)); err != nil {
		t.Fatalf("create session: %v", err)
	}
	uid, ok, err := s.SessionUserID("th1", now)
	if err != nil || !ok || uid != u.ID {
		t.Fatalf("SessionUserID = %q, %v, %v; want %q, true, nil", uid, ok, err, u.ID)
	}
	if _, ok, _ := s.SessionUserID("th1", now.Add(2*time.Hour)); ok {
		t.Fatal("expired session still resolves")
	}
	if _, ok, _ := s.SessionUserID("missing", now); ok {
		t.Fatal("unknown session resolves")
	}
	if err := s.DeleteExpiredSessions(now.Add(2 * time.Hour)); err != nil {
		t.Fatalf("delete expired: %v", err)
	}
	if _, ok, _ := s.SessionUserID("th1", now); ok {
		t.Fatal("session survived DeleteExpiredSessions")
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	s := openTest(t)

	type demo struct {
		Name string `json:"name"`
		N    int    `json:"n"`
	}
	if found, err := s.GetSetting("missing", &demo{}); err != nil || found {
		t.Fatalf("GetSetting(missing) = %v, %v; want false, nil", found, err)
	}
	if err := s.PutSetting("demo", demo{Name: "x", N: 7}); err != nil {
		t.Fatalf("put: %v", err)
	}
	var got demo
	found, err := s.GetSetting("demo", &got)
	if err != nil || !found || got.N != 7 || got.Name != "x" {
		t.Fatalf("get = %+v, %v, %v", got, found, err)
	}
	if err := s.PutSetting("demo", demo{Name: "y", N: 8}); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if _, err := s.DB().Exec(`SELECT 1`); err != nil {
		t.Fatalf("db handle: %v", err)
	}
}

func TestSecretsRoundTrip(t *testing.T) {
	s := openTest(t)

	if _, found, err := s.Secret("nope"); err != nil || found {
		t.Fatalf("Secret(nope) = %v, %v; want false, nil", found, err)
	}
	if err := s.PutSecret("repo.pw", []byte("ciphertext-1")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := s.PutSecret("repo.pw", []byte("ciphertext-2")); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	ct, found, err := s.Secret("repo.pw")
	if err != nil || !found || string(ct) != "ciphertext-2" {
		t.Fatalf("get = %q, %v, %v", ct, found, err)
	}
	keys, err := s.SecretKeys()
	if err != nil || len(keys) != 1 || keys[0] != "repo.pw" {
		t.Fatalf("keys = %v, %v", keys, err)
	}
	if err := s.DeleteSecret("repo.pw"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, found, _ := s.Secret("repo.pw"); found {
		t.Fatal("secret survived delete")
	}
}
