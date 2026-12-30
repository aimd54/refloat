// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package refloat exposes repository-level embedded assets.
package refloat

import "embed"

// OpenAPISpec is the hand-maintained API contract, served at
// /api/v1/openapi.yaml and kept current milestone by milestone.
//
//go:embed openapi.yaml
var OpenAPISpec []byte

// ProbesFS carries the seed probe specs (design doc, "Probe
// library"). They are structured for later extraction into the
// community refloat-probes repository; user overrides load from
// <data>/probes at runtime.
//
//go:embed probes/*.yaml
var ProbesFS embed.FS

// LicensesFS carries Refloat's own licences and the notices of the Go
// modules and backup tools it is distributed with (see tools/notices).
// The web interface's notices are part of its build, in web/dist.
//
//go:embed LICENSE LICENSING.md probes/LICENSE third_party/*.txt
var LicensesFS embed.FS
