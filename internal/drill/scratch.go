// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	// scratchDir holds one workspace per run, named by its ID, under the
	// data directory.
	scratchDir = "drill-scratch"
	// toolStateDir holds a run's caches and connections of the backup
	// tools, in its workspace.
	toolStateDir = "tools"
)

// recordToolState notes how much the backup tools wrote to their caches
// during the run.
func recordToolState(rc *runContext) {
	var size int64
	err := filepath.WalkDir(filepath.Join(rc.workspace, toolStateDir), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		size += info.Size()
		return nil
	})
	if size == 0 && (err == nil || errors.Is(err, fs.ErrNotExist)) {
		return
	}
	rc.metrics["tool_cache_bytes"] = size
	rc.evidence.Step("cache", "remove the cache the backup tool filled from the repository during this run", humanBytes(size), err)
}

// removeLeftScratch deletes the workspaces of runs that a previous process
// did not finish.
func (e *Engine) removeLeftScratch() error {
	root := filepath.Join(e.dataDir, scratchDir)
	left, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range left {
		run, err := e.st.DrillRunByID(d.Name())
		if err != nil {
			errs = append(errs, fmt.Errorf("look up run %s: %w", d.Name(), err))
			continue
		}
		if run == nil || run.StartedAt < e.created {
			errs = append(errs, os.RemoveAll(filepath.Join(root, d.Name())))
		}
	}
	return errors.Join(errs...)
}
