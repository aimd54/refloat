// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"slices"
	"time"
)

// DrillLabel is set to "true" on every container, network and volume a
// restore drill creates.
const DrillLabel = "app.refloat.io/drill"

// anonymousLabel is set by Docker on the volumes it names itself.
const anonymousLabel = "com.docker.volume.anonymous"

// Docker creates the anonymous volumes of a container before it lists the
// container. One this recent that nothing mounts waits for the next run.
const volumeGrace = 10 * time.Second

func isSandbox(labels map[string]string) bool { return labels[DrillLabel] == "true" }

// dropSandboxes removes the objects of running drills from a snapshot.
// Docker gives the anonymous volumes of a sandbox container no drill
// label: they are recognised by the container that mounts them, and left
// out while that container is not listed yet.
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
		if inApp[v.Name] {
			return isSandbox(v.Labels)
		}
		return isSandbox(v.Labels) || inSandbox[v.Name] || isUnclaimed(v, s.engineTime)
	})
}

// isUnclaimed reports whether an unmounted volume may belong to a container
// that Docker is creating, a sandbox's or an app's.
func isUnclaimed(v VolumeInfo, now time.Time) bool {
	if _, ok := v.Labels[anonymousLabel]; !ok || now.IsZero() {
		return false
	}
	created, err := time.Parse(time.RFC3339Nano, v.Created)
	return err == nil && created.After(now.Add(-volumeGrace))
}
