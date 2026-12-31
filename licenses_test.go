// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package refloat

import (
	"bytes"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"
)

const (
	copyrightLine = "Copyright The Refloat Authors"
	spdxTag       = "SPDX-License-Identifier:"
)

// licenseFor returns the SPDX identifier a file must declare.
func licenseFor(name string) string {
	if strings.HasPrefix(name, "probes/") {
		return "Apache-2.0"
	}
	if name == "examples/l4-trial/apps/paperless/compose.yaml" {
		return "GPL-3.0-only"
	}
	return "AGPL-3.0-only"
}

// headerExempt lists the tracked files that carry no header: prose,
// licence texts, generated files, and formats without comments.
func headerExempt(name string) bool {
	for _, dir := range []string{"web/dist/", "web/licenses/", "third_party/"} {
		if strings.HasPrefix(name, dir) {
			return true
		}
	}
	switch path.Ext(name) {
	case ".md", ".json", ".jsonl", ".csv", ".svg", ".png", ".gif":
		return true
	}
	switch path.Base(name) {
	case "LICENSE", "go.sum", "mise.lock", "public-root":
		return true
	}
	return false
}

// checkHeader returns what is wrong with a file's header, or "". Only a
// shebang, a doctype or an opening comment mark may come before it.
func checkHeader(name string, content []byte) string {
	var lines []string
	for _, l := range strings.SplitN(string(content), "\n", 8) {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "#!"), strings.EqualFold(l, "<!doctype html>"),
			l == "<!--", l == "/*", l == "{{- /*":
			continue
		}
		for _, mark := range []string{"//", "--", "#", "/*"} {
			l = strings.TrimSpace(strings.TrimPrefix(l, mark))
		}
		lines = append(lines, l)
	}
	if len(lines) < 2 || lines[0] != copyrightLine {
		return "does not start with " + `"` + copyrightLine + `"`
	}
	want := spdxTag + " " + licenseFor(name)
	if lines[1] != want {
		return `second header line is "` + lines[1] + `", want "` + want + `"`
	}
	return ""
}

// TestSourceFilesDeclareTheirLicense covers every file git tracks or
// would track, so a new file type needs a header or an exemption.
func TestSourceFilesDeclareTheirLicense(t *testing.T) {
	out, err := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	checked := map[string]int{}
	for _, name := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if headerExempt(name) {
			continue
		}
		content, err := os.ReadFile(name)
		if os.IsNotExist(err) {
			continue // deleted in the working tree
		}
		if err != nil {
			t.Fatal(err)
		}
		if problem := checkHeader(name, content); problem != "" {
			t.Errorf("%s: %s", name, problem)
		}
		checked[licenseFor(name)]++
	}
	if checked["AGPL-3.0-only"] < 200 || checked["Apache-2.0"] < 3 {
		t.Errorf("only checked %v files; the listing is incomplete", checked)
	}
}

func TestCheckHeader(t *testing.T) {
	const agpl = "// Copyright The Refloat Authors\n// SPDX-License-Identifier: AGPL-3.0-only\n"
	const apache = "# Copyright The Refloat Authors\n# SPDX-License-Identifier: Apache-2.0\n"
	cases := []struct {
		name, file, content string
		ok                  bool
	}{
		{"go", "a.go", agpl + "\npackage a\n", true},
		{"shell after its shebang", "a.sh", "#!/bin/sh\n" + strings.ReplaceAll(agpl, "//", "#"), true},
		{"probe", "probes/a.yaml", apache, true},
		{"missing", "a.go", "package a\n", false},
		{"empty", "a.go", "", false},
		{"not at the top", "a.go", "package a\n" + agpl, false},
		{"apache outside probes", "a.yaml", apache, false},
		{"agpl in probes", "probes/a.yaml", strings.ReplaceAll(agpl, "//", "#"), false},
		{"other identifier", "a.go", strings.ReplaceAll(agpl, "only", "or-later"), false},
	}
	for _, c := range cases {
		if got := checkHeader(c.file, []byte(c.content)); (got == "") != c.ok {
			t.Errorf("%s: checkHeader = %q, want ok=%v", c.name, got, c.ok)
		}
	}
}

func TestLicenseTexts(t *testing.T) {
	for name, title := range map[string]string{
		"LICENSE":        "GNU AFFERO GENERAL PUBLIC LICENSE",
		"probes/LICENSE": "Apache License",
	} {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if first, _, _ := bytes.Cut(text, []byte("\n")); strings.TrimSpace(string(first)) != title {
			t.Errorf("%s starts with %q, want %q", name, first, title)
		}
	}
}
