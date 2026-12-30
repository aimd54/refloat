// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package tools opens the backup.Tool for a repository's kind: restic,
// borg or kopia. Each tool's binary is found by its setting, then its
// REFLOAT_<TOOL>_BIN variable, then .tools/, then PATH; its caches live
// in the data directory.
package tools

import (
	"fmt"
	"path/filepath"
	"sync"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/borg"
	"github.com/aimd54/refloat/internal/kopia"
	"github.com/aimd54/refloat/internal/restic"
	"github.com/aimd54/refloat/internal/store"
)

// Opener hands out one Tool per kind and keeps it, so a tool's state
// (kopia's connections) lasts across runs.
type Opener struct {
	st      *store.Store
	dataDir string

	mu    sync.Mutex
	tools map[string]backup.Tool
}

func New(st *store.Store, dataDir string) *Opener {
	return &Opener{st: st, dataDir: dataDir, tools: map[string]backup.Tool{}}
}

// settingKey holds a tool's optional binary path, as {"path": "…"}.
// restic's predates the others and sits with its collector settings.
func settingKey(kind string) string {
	if kind == backup.KindRestic {
		return "collector.restic"
	}
	return "backup." + kind
}

// Open returns the Tool for kind.
func (o *Opener) Open(kind string) (backup.Tool, error) {
	if kind == "" {
		kind = backup.KindRestic
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if t, ok := o.tools[kind]; ok {
		return t, nil
	}
	var cfg struct {
		Path string `json:"path,omitempty"`
	}
	if o.st != nil {
		if _, err := o.st.GetSetting(settingKey(kind), &cfg); err != nil {
			return nil, err
		}
	}
	var t backup.Tool
	switch kind {
	case backup.KindRestic:
		bin, err := restic.ResolveBinary(cfg.Path)
		if err != nil {
			return nil, err
		}
		t = &restic.Runner{Bin: bin, CacheDir: filepath.Join(o.dataDir, "restic-cache")}
	case backup.KindBorg:
		bin, err := borg.ResolveBinary(cfg.Path)
		if err != nil {
			return nil, err
		}
		t = &borg.Runner{Bin: bin, BaseDir: filepath.Join(o.dataDir, "borg")}
	case backup.KindKopia:
		bin, err := kopia.ResolveBinary(cfg.Path)
		if err != nil {
			return nil, err
		}
		t = &kopia.Runner{Bin: bin, ConfigDir: filepath.Join(o.dataDir, "kopia")}
	default:
		return nil, fmt.Errorf("unknown repository kind %q", kind)
	}
	o.tools[kind] = t
	return t, nil
}

// Lister is Open narrowed to what the collector needs.
func (o *Opener) Lister(kind string) (backup.Lister, error) { return o.Open(kind) }
