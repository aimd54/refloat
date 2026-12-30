// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package web embeds the built single-page UI so the refloat binary is
// fully self-contained (air-gap rule: no CDN, no runtime fetches).
// dist/ is committed; rebuild it with `make web`.
package web

import "embed"

//go:embed all:dist
var DistFS embed.FS
