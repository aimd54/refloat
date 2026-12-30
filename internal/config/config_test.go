// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package config

import "testing"

func TestSourceURL(t *testing.T) {
	for value, ok := range map[string]bool{
		"":                                true,
		"https://git.example/me/fork":     true,
		"http://git.internal/fork/tree/1": true,
		"javascript:alert(1)":             false,
		"git.example/me/fork":             false,
		"https://":                        false,
	} {
		t.Setenv("REFLOAT_DATA_DIR", t.TempDir())
		t.Setenv("REFLOAT_SOURCE_URL", value)
		cfg, err := Load()
		if (err == nil) != ok {
			t.Errorf("REFLOAT_SOURCE_URL=%q: err = %v, want ok=%v", value, err, ok)
		}
		if ok && cfg.SourceURL != value {
			t.Errorf("SourceURL = %q, want %q", cfg.SourceURL, value)
		}
	}
}

// TestDemoListensOnLocalhost: a demo has no sign-in, so it is reachable from
// other machines only when REFLOAT_LISTEN says so.
func TestDemoListensOnLocalhost(t *testing.T) {
	t.Setenv("REFLOAT_DEMO", "1")
	t.Setenv("TMPDIR", t.TempDir())
	for listen, want := range map[string]string{"": "127.0.0.1:8080", ":9000": ":9000"} {
		t.Setenv("REFLOAT_LISTEN", listen)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Listen != want {
			t.Errorf("REFLOAT_LISTEN=%q: demo listens on %q, want %q", listen, cfg.Listen, want)
		}
	}
}
