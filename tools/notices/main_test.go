// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestGoNoticesAreCurrent fails when a linked module was added, removed
// or changed its licence since `make notices` ran.
func TestGoNoticesAreCurrent(t *testing.T) {
	got, err := goNotices("../..")
	if err != nil {
		t.Fatal(err)
	}
	if got != read(t, "third_party/go-modules.txt") {
		t.Error("third_party/go-modules.txt is stale: run `make notices`")
	}
}

// TestToolNoticesMatchPinnedVersions ties the notices of the backup
// tools to the versions the Makefile and the image download.
func TestToolNoticesMatchPinnedVersions(t *testing.T) {
	makefile, dockerfile := read(t, "Makefile"), read(t, "Dockerfile")
	for _, c := range []struct{ variable, file, line string }{
		{"RESTIC_VERSION", "third_party/restic-kopia.txt", "restic: github.com/restic/restic@v%s,"},
		{"KOPIA_VERSION", "third_party/restic-kopia.txt", "kopia: github.com/kopia/kopia@v%s,"},
		{"BORG_VERSION", "third_party/borg.txt", "The borg %s build shipped"},
	} {
		m := regexp.MustCompile(c.variable + `\s*:=\s*(\S+)`).FindStringSubmatch(makefile)
		if m == nil {
			t.Fatalf("%s not found in the Makefile", c.variable)
		}
		if !strings.Contains(dockerfile, "ARG "+c.variable+"="+m[1]+"\n") {
			t.Errorf("the Dockerfile does not pin %s=%s", c.variable, m[1])
		}
		if want := strings.Replace(c.line, "%s", m[1], 1); !strings.Contains(read(t, c.file), want) {
			t.Errorf("%s lacks %q: run `make notices`", c.file, want)
		}
	}
}
