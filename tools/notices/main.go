// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Command notices prints the licence texts of the Go code Refloat
// distributes. `notices go` covers the modules linked into the refloat
// binary; `notices tools restic@v1.2.3 kopia@v1.2.3` covers the pinned
// backup tools in .tools and the modules linked into them.
package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

func main() {
	var out string
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "go":
		out, err = goNotices(".")
	case len(os.Args) > 2 && os.Args[1] == "tools":
		out, err = toolNotices(os.Args[2:])
	default:
		err = errors.New("usage: notices go | notices tools NAME@VERSION [NAME@VERSION]")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
	fmt.Print(out)
}

// texts groups component names by licence text, so a text shared by
// many components is printed once.
type texts map[string][]string

var licenseFile = regexp.MustCompile(`(?i)(^|\.)(licen[cs]e|copying|notice|patents)([-.].*)?$`)

// add records every licence file directly in dir, and fails when a
// component has none.
func (t texts) add(name, dir string) error {
	found, err := t.addOptional(name, dir)
	if err == nil && !found {
		err = fmt.Errorf("%s: no licence file in %s", name, dir)
	}
	return err
}

func (t texts) addOptional(name, dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	found := false
	for _, e := range entries {
		if e.IsDir() || !licenseFile.MatchString(e.Name()) || filepath.Ext(e.Name()) == ".go" {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return false, err
		}
		body = bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n"))
		text := strings.Trim(string(body), "\n")
		if names := t[text]; len(names) == 0 || names[len(names)-1] != name {
			t[text] = append(names, name)
		}
		found = true
	}
	return found, nil
}

func (t texts) render(intro string) string {
	type section struct{ names, text string }
	var sections []section
	for text, names := range t {
		sort.Strings(names)
		sections = append(sections, section{strings.Join(names, "\n"), text})
	}
	sort.Slice(sections, func(i, j int) bool {
		a, b := sections[i], sections[j]
		return a.names < b.names || a.names == b.names && a.text < b.text
	})
	rule := strings.Repeat("=", 72)
	var b strings.Builder
	b.WriteString(intro)
	for _, s := range sections {
		fmt.Fprintf(&b, "\n%s\n%s\n%s\n\n%s\n", rule, s.names, rule, s.text)
	}
	return b.String()
}

// goNotices lists modules without versions: go.mod holds those, and a
// version bump that keeps its licence leaves this text unchanged.
func goNotices(root string) (string, error) {
	t := texts{}
	goroot, err := run(root, nil, "go", "env", "GOROOT")
	if err != nil {
		return "", err
	}
	if err := t.add("The Go standard library", strings.TrimSpace(string(goroot))); err != nil {
		return "", err
	}
	type pkg struct {
		Dir    string
		Module *struct {
			Path, Dir string
			Main      bool
		}
	}
	seen := map[string]bool{}
	for _, arch := range []string{"amd64", "arm64"} {
		out, err := run(root, []string{"GOOS=linux", "GOARCH=" + arch, "CGO_ENABLED=0"},
			"go", "list", "-deps", "-json=Dir,Module", "./cmd/refloat")
		if err != nil {
			return "", err
		}
		for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
			var p pkg
			if err := dec.Decode(&p); err != nil {
				return "", err
			}
			if p.Module == nil || p.Module.Main {
				continue
			}
			if !seen[p.Module.Dir] {
				seen[p.Module.Dir] = true
				if err := t.add(p.Module.Path, p.Module.Dir); err != nil {
					return "", err
				}
			}
			// Code copied from elsewhere keeps its licence beside it.
			for dir := p.Dir; dir != p.Module.Dir && !seen[dir]; dir = filepath.Dir(dir) {
				seen[dir] = true
				rel, err := filepath.Rel(p.Module.Dir, dir)
				if err != nil {
					return "", err
				}
				if _, err := t.addOptional(p.Module.Path+"/"+filepath.ToSlash(rel), dir); err != nil {
					return "", err
				}
			}
		}
	}
	return t.render("Go modules linked into the refloat binary. Their versions are in go.mod\n" +
		"and in the binary itself (go version -m); each module path is also the\n" +
		"address of its source.\n"), nil
}

func toolNotices(tools []string) (string, error) {
	t := texts{}
	intro := "The restic and kopia release binaries shipped in the Refloat image, and\n" +
		"the Go modules linked into them. Each path is also the address of the\n" +
		"source, at the version shown.\n\n"
	mods := map[string]bool{}
	for _, tool := range tools {
		name, version, ok := strings.Cut(tool, "@")
		if !ok {
			return "", fmt.Errorf("%q is not NAME@VERSION", tool)
		}
		info, err := buildinfo.ReadFile(filepath.Join(".tools", name))
		if err != nil {
			return "", fmt.Errorf("%w (run `make tools`)", err)
		}
		mods[info.Main.Path+"@"+version] = true
		intro += fmt.Sprintf("%s: %s@%s, built with %s\n", name, info.Main.Path, version, info.GoVersion)
		for _, d := range info.Deps {
			if d.Replace != nil {
				d = d.Replace
			}
			mods[d.Path+"@"+d.Version] = true
		}
	}
	goroot, err := run(".", nil, "go", "env", "GOROOT")
	if err != nil {
		return "", err
	}
	if err := t.add("The Go standard library", strings.TrimSpace(string(goroot))); err != nil {
		return "", err
	}
	args := []string{"mod", "download", "-json"}
	for m := range mods {
		args = append(args, m)
	}
	sort.Strings(args[3:])
	out, err := run(os.TempDir(), nil, "go", args...)
	if err != nil {
		return "", err
	}
	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var m struct{ Path, Version, Dir string }
		if err := dec.Decode(&m); err != nil {
			return "", err
		}
		if err := t.addTree(m.Path+"@"+m.Version, m.Dir); err != nil {
			return "", err
		}
	}
	return t.render(intro), nil
}

// addTree covers a module whose linked packages are unknown: its root
// and every directory below that carries its own licence.
func (t texts) addTree(name, root string) error {
	found := false
	err := filepath.WalkDir(root, func(dir string, e fs.DirEntry, err error) error {
		if err != nil || !e.IsDir() {
			return err
		}
		if b := e.Name(); dir != root && (b == "testdata" || b == "vendor" || b == "node_modules" || b[0] == '.' || b[0] == '_') {
			return filepath.SkipDir
		}
		label := name
		if rel, _ := filepath.Rel(root, dir); rel != "." {
			label += " " + filepath.ToSlash(rel)
		}
		ok, err := t.addOptional(label, dir)
		found = found || ok
		return err
	})
	if err == nil && !found {
		err = fmt.Errorf("%s: no licence file", name)
	}
	return err
}

func run(dir string, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", name, args[0], err, stderr.String())
	}
	return out, nil
}
