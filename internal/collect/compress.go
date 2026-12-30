// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package collect runs pull-based collectors on schedules and stores
// their observations. The collectors themselves live in subpackages.
package collect

import (
	"github.com/klauspost/compress/zstd"
)

var (
	zstdEnc, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
	zstdDec, _ = zstd.NewReader(nil)
)

// Compress zstd-compresses an observation payload for storage.
func Compress(data []byte) []byte {
	return zstdEnc.EncodeAll(data, make([]byte, 0, len(data)/3))
}

// Decompress reverses Compress.
func Decompress(data []byte) ([]byte, error) {
	return zstdDec.DecodeAll(data, nil)
}
