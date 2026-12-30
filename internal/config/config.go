// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package config loads process configuration from the environment.
package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// Config is the bootstrap configuration. Everything else (collectors,
// repos, budgets, notifications) lives in the database, editable via UI.
type Config struct {
	// DataDir holds the SQLite database, evidence bundles, exports,
	// and the generated age key. REFLOAT_DATA_DIR, default "data".
	DataDir string
	// Listen is the HTTP listen address. REFLOAT_LISTEN, default ":8080".
	Listen string
	// AgeKeyFile is the age identity used to encrypt stored secrets.
	// REFLOAT_AGE_KEY_FILE, default "<DataDir>/age.key".
	AgeKeyFile string
	// Demo runs against a simulated lab in a throwaway data directory
	// (see internal/demo). REFLOAT_DEMO=1, or the -demo flag.
	Demo bool
	// SourceURL replaces the interface's "Source code" link, for whoever
	// runs a modified build. REFLOAT_SOURCE_URL, default: the published
	// repository at the commit the binary was built from.
	SourceURL string
}

func Load() (Config, error) {
	cfg := Config{
		DataDir: envOr("REFLOAT_DATA_DIR", "data"),
		Listen:  envOr("REFLOAT_LISTEN", ":8080"),
		Demo:    truthy(os.Getenv("REFLOAT_DEMO")),

		SourceURL: os.Getenv("REFLOAT_SOURCE_URL"),
	}
	if cfg.SourceURL != "" {
		u, err := url.Parse(cfg.SourceURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return cfg, fmt.Errorf("REFLOAT_SOURCE_URL %q is not an http(s) address", cfg.SourceURL)
		}
	}
	if cfg.Demo {
		return cfg, cfg.UseDemo()
	}
	cfg.AgeKeyFile = envOr("REFLOAT_AGE_KEY_FILE", filepath.Join(cfg.DataDir, "age.key"))

	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return cfg, fmt.Errorf("create data dir: %w", err)
	}
	return cfg, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// UseDemo points the data directory at a fresh temporary one, so a demo
// never reads or writes a real installation's data. The caller removes
// it on exit.
func (c *Config) UseDemo() error {
	dir, err := os.MkdirTemp("", "refloat-demo-")
	if err != nil {
		return fmt.Errorf("create demo data dir: %w", err)
	}
	c.Demo = true
	if os.Getenv("REFLOAT_LISTEN") == "" {
		c.Listen = "127.0.0.1:8080" // a demo has no sign-in
	}
	c.DataDir = dir
	c.AgeKeyFile = filepath.Join(dir, "age.key")
	return nil
}

func truthy(v string) bool {
	switch v {
	case "1", "true", "TRUE", "True", "yes", "on":
		return true
	}
	return false
}
