// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"slices"
	"testing"
)

func TestImageEnvNames(t *testing.T) {
	got := imageEnvNames([]EnvVar{
		{Name: "VALKEY_VERSION", Value: "9.0.1"},
		{Name: "GPG_KEY", Value: "overridden"},
		{Name: "REDIS_PASSWORD", Value: "s3cret"},
	}, []string{"VALKEY_VERSION=9.0.1", "GPG_KEY=ABCD", "PATH=/usr/bin"})
	if want := []string{"VALKEY_VERSION"}; !slices.Equal(got, want) {
		t.Errorf("imageEnvNames = %v; want %v", got, want)
	}
	attrs := containerAttrs(ContainerInfo{ImageEnv: got})
	if names, _ := attrs["image_env"].([]string); !slices.Equal(names, got) {
		t.Errorf("image_env attribute = %v; want %v", attrs["image_env"], got)
	}
}
