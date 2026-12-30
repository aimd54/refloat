// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import "slices"

// DrillLabel is set to "true" on every container, network and volume a
// restore drill creates.
const DrillLabel = "app.refloat.io/drill"

func isSandbox(labels map[string]string) bool { return labels[DrillLabel] == "true" }

// dropSandboxes removes the objects of running drills from a snapshot.
// Docker gives the anonymous volumes of a sandbox container no drill
// label: they are recognised by the container that mounts them.
func dropSandboxes(s *Snapshot) {
	inSandbox, inApp := map[string]bool{}, map[string]bool{}
	for _, name := range s.sandboxVolumes {
		inSandbox[name] = true
	}
	for _, c := range s.Containers {
		mounted := inApp
		if isSandbox(c.Labels) {
			mounted = inSandbox
		}
		for _, m := range c.Mounts {
			if m.Type == "volume" {
				mounted[m.Name] = true
			}
		}
	}
	s.Containers = slices.DeleteFunc(s.Containers, func(c ContainerInfo) bool { return isSandbox(c.Labels) })
	s.Networks = slices.DeleteFunc(s.Networks, func(n NetworkInfo) bool { return isSandbox(n.Labels) })
	s.Volumes = slices.DeleteFunc(s.Volumes, func(v VolumeInfo) bool {
		return isSandbox(v.Labels) || inSandbox[v.Name] && !inApp[v.Name]
	})
}
