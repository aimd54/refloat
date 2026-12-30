// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"strings"
	"testing"
)

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := hashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("unexpected hash format: %s", hash)
	}

	ok, err := verifyPassword("correct horse battery staple", hash)
	if err != nil || !ok {
		t.Fatalf("verify(correct) = %v, %v; want true, nil", ok, err)
	}
	ok, err = verifyPassword("wrong password", hash)
	if err != nil || ok {
		t.Fatalf("verify(wrong) = %v, %v; want false, nil", ok, err)
	}
	if _, err := verifyPassword("x", "$md5$nope"); err == nil {
		t.Fatal("expected error for malformed hash")
	}

	hash2, _ := hashPassword("correct horse battery staple")
	if hash == hash2 {
		t.Fatal("two hashes of the same password should differ (random salt)")
	}
}
