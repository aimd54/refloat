// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

// NewID returns a 32-hex-char random identifier.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // the kernel CSPRNG failing is not a recoverable state
	}
	return hex.EncodeToString(b[:])
}

// tsLayout is RFC 3339 UTC with fixed-width nanoseconds. The padding is
// load-bearing: reconciliation compares timestamps lexicographically in
// SQL, and trimmed fractional seconds (RFC3339Nano) would break the
// ordering ("…48.5Z" sorts after "…48.55Z").
const tsLayout = "2006-01-02T15:04:05.000000000Z"

// Now returns the canonical timestamp representation used across the schema.
func Now() string { return time.Now().UTC().Format(tsLayout) }

// FormatTime renders any time in the schema's canonical representation.
func FormatTime(t time.Time) string { return t.UTC().Format(tsLayout) }
