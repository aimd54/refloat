// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package version

import "testing"

func TestSourceURL(t *testing.T) {
	commit, modified := Commit, Modified
	t.Cleanup(func() { Commit, Modified = commit, modified })

	const sha = "0123456789abcdef0123456789abcdef01234567"
	cases := []struct {
		commit   string
		modified bool
		url      string
		exact    bool
	}{
		{sha, false, Repository + "/tree/" + sha, true},
		{sha, true, Repository + "/tree/" + sha, false},
		{"unknown", false, Repository, false},
		{"", false, Repository, false},
		{"../../elsewhere", false, Repository, false},
	}
	for _, c := range cases {
		Commit, Modified = c.commit, c.modified
		if got := SourceURL(); got != c.url || ExactSource() != c.exact {
			t.Errorf("commit %q modified %v: %s exact=%v; want %s exact=%v",
				c.commit, c.modified, got, ExactSource(), c.url, c.exact)
		}
	}
}
