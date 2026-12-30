// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package probe

import "encoding/json"

// Fallback is the degraded-mode probe used when no spec matches
// (design doc, "Probe library"): the container's own HEALTHCHECK if
// defined, else TCP/HTTP on the first exposed port. It keeps every
// app drillable.
type Fallback struct {
	UseHealthcheck bool `json:"use_healthcheck"`
	Port           int  `json:"port,omitempty"` // container port for a TCP/HTTP probe
}

// BuildFallback derives the fallback probe from a container entity's
// attrs (as stored by the docker collector).
func BuildFallback(containerAttrs json.RawMessage) Fallback {
	var attrs struct {
		HasHealthcheck bool `json:"has_healthcheck"`
		Ports          []struct {
			ContainerPort int `json:"container_port"`
		} `json:"ports"`
	}
	_ = json.Unmarshal(containerAttrs, &attrs)
	if attrs.HasHealthcheck {
		return Fallback{UseHealthcheck: true}
	}
	f := Fallback{}
	for _, p := range attrs.Ports {
		if p.ContainerPort > 0 && (f.Port == 0 || p.ContainerPort < f.Port) {
			f.Port = p.ContainerPort
		}
	}
	return f
}
