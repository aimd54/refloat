// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package version holds build-time version information.
package version

import (
	"regexp"
	"runtime/debug"
)

// Repository is where Refloat's source is published.
const Repository = "https://github.com/aimd54/refloat"

// Overridden at build time via
// -ldflags "-X github.com/aimd54/refloat/internal/version.Version=… -X …Commit=…".
var (
	Version = "0.1.2-dev"
	Commit  = "unknown"
)

// Modified reports that the binary was built from a checkout with
// uncommitted changes, so no commit holds its exact source.
var Modified bool

var commitHash = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

func init() {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return
	}
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			if !commitHash.MatchString(Commit) {
				Commit = s.Value
			}
		case "vcs.modified":
			Modified = s.Value == "true"
		}
	}
}

// ExactSource reports whether SourceURL names the commit this binary was
// built from, with no local changes on top.
func ExactSource() bool { return commitHash.MatchString(Commit) && !Modified }

// SourceURL is the address of the running code: the published repository
// at the built commit, or its front page when the commit is unknown.
func SourceURL() string {
	if !commitHash.MatchString(Commit) {
		return Repository
	}
	return Repository + "/tree/" + Commit
}
