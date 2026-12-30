// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package main

import "testing"

func TestIsCommand(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"-demo"}, false},
		{[]string{"--demo"}, false},
		{[]string{"-demo=true"}, false},
		{[]string{"rehearse", "--project", "x"}, true},
		{[]string{"help"}, true},
		{[]string{"-h"}, true},
		{[]string{"-help"}, true},
		{[]string{"--help"}, true},
		{[]string{"bogus"}, true},
	}
	for _, c := range cases {
		if got := isCommand(c.args); got != c.want {
			t.Errorf("isCommand(%q) = %v, want %v", c.args, got, c.want)
		}
	}
}
