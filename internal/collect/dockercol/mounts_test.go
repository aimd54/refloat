// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"reflect"
	"testing"

	"github.com/moby/moby/api/types/container"
)

// The engine lists the mounts of a container in any order.
func TestContainerMountsInFixedOrder(t *testing.T) {
	a := container.MountPoint{Type: "bind", Source: "/srv/a", Destination: "/a"}
	b := container.MountPoint{Type: "volume", Name: "b", Destination: "/b"}
	c := container.MountPoint{Type: "volume", Name: "c", Destination: "/c"}
	for _, mounts := range [][]container.MountPoint{{a, b, c}, {c, b, a}, {b, a, c}} {
		var got []string
		for _, m := range toContainerInfo(container.InspectResponse{Mounts: mounts}).Mounts {
			got = append(got, m.Destination)
		}
		if want := []string{"/a", "/b", "/c"}; !reflect.DeepEqual(got, want) {
			t.Errorf("mounts = %v; want %v", got, want)
		}
	}
}
