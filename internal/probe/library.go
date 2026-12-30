// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package probe

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	refloat "github.com/aimd54/refloat"
	"github.com/aimd54/refloat/internal/store"
)

// Library holds the loaded specs: embedded seeds plus user overrides.
// A user spec with the same name replaces the embedded one.
type Library struct {
	specs map[string]entry
}

type entry struct {
	spec   *Spec
	source string // embedded | user
	raw    string
}

// LoadLibrary loads the embedded specs and then any *.yaml under
// userDir (which may not exist).
func LoadLibrary(userDir string) (*Library, error) {
	lib := &Library{specs: map[string]entry{}}

	err := fs.WalkDir(refloat.ProbesFS, "probes", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".yaml") {
			return err
		}
		raw, err := refloat.ProbesFS.ReadFile(path)
		if err != nil {
			return err
		}
		spec, err := Parse(raw)
		if err != nil {
			return fmt.Errorf("embedded %s: %w", path, err)
		}
		lib.specs[spec.Metadata.Name] = entry{spec: spec, source: "embedded", raw: string(raw)}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if userDir != "" {
		files, err := filepath.Glob(filepath.Join(userDir, "*.yaml"))
		if err != nil {
			return nil, err
		}
		for _, path := range files {
			raw, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			spec, err := Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("user probe %s: %w", path, err)
			}
			lib.specs[spec.Metadata.Name] = entry{spec: spec, source: "user", raw: string(raw)}
		}
	}
	return lib, nil
}

// MatchContainer finds the first spec (alphabetical, for determinism)
// matching the container.
func (l *Library) MatchContainer(image, composeService string) *Spec {
	for _, name := range l.Names() {
		if e := l.specs[name]; e.spec.MatchesContainer(image, composeService) {
			return e.spec
		}
	}
	return nil
}

func (l *Library) Get(name string) *Spec {
	if e, ok := l.specs[name]; ok {
		return e.spec
	}
	return nil
}

func (l *Library) Names() []string {
	names := make([]string, 0, len(l.specs))
	for name := range l.specs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Persist mirrors the loaded library into the probe_specs table so the
// API and UI can list what this instance knows.
func (l *Library) Persist(st *store.Store) error {
	for _, name := range l.Names() {
		e := l.specs[name]
		if err := st.UpsertProbeSpec(name, e.source, e.raw); err != nil {
			return err
		}
	}
	return nil
}
