// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package mapping

import "sort"

// SnapshotSubjects lists every distinct (repo, path) pair present in
// inventoried snapshots: the subjects a mapping can confirm. Sorted by
// path, then repo, so a parent directory comes before its children.
func (m *Mapper) SnapshotSubjects() ([]Subject, error) {
	paths, err := m.snapshotPaths()
	if err != nil {
		return nil, err
	}
	out := make([]Subject, 0, len(paths))
	for _, p := range paths {
		out = append(out, Subject{RepoID: p.repoID, Path: p.path})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].RepoID < out[j].RepoID
	})
	return out, nil
}
