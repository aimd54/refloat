// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package refloat

import (
	"os"
	"regexp"
	"testing"
)

var (
	proxyImage  = regexp.MustCompile(`linuxserver/socket-proxy[:@]\S*`)
	pinnedProxy = regexp.MustCompile(`^linuxserver/socket-proxy:\d+\.\d+\.\d+@sha256:[0-9a-f]{64}$`)
)

// TestSocketProxyPinned checks that every place that offers the socket
// proxy names a release and its digest.
func TestSocketProxyPinned(t *testing.T) {
	for file, want := range map[string]int{
		"deploy/compose.yaml":          2,
		"docs/socket-proxy.md":         3,
		"web/src/views/WizardView.vue": 1,
	} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		refs := proxyImage.FindAllString(string(raw), -1)
		if len(refs) != want {
			t.Errorf("%s names the image %d times; want %d", file, len(refs), want)
		}
		for _, ref := range refs {
			if !pinnedProxy.MatchString(ref) {
				t.Errorf("%s: %s is not pinned to a release and a digest", file, ref)
			}
		}
	}
}
