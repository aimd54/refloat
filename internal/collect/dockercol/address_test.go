// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package dockercol

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aimd54/refloat/internal/secret"
)

func TestDockerErrorsHoldNoCredentials(t *testing.T) {
	for _, addr := range []string{"tcp://bob:hunter2@127.0.0.1:1", "tcp://me@example.com:hunter2@127.0.0.1:1"} {
		for _, host := range []string{addr, ""} {
			t.Setenv("DOCKER_HOST", addr)
			cli, err := newDockerClient(host)
			if err != nil {
				t.Errorf("%q: %v", host, err)
				continue
			}
			_, err = cli.Snapshot(context.Background())
			cli.Close()
			if err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") || strings.Contains(err.Error(), "hun") {
				t.Errorf("%q: error %v; want one that names the host only", host, err)
			}
		}
	}
}

func TestUnclearDockerHostIsRefused(t *testing.T) {
	const addr = "tcp://localhost:12/hunter2@127.0.0.1:1"
	if _, err := newDockerClient(addr); !errors.Is(err, secret.ErrDockerHost) {
		t.Errorf("error = %v", err)
	}
	if _, err := NewTLSClient(addr, t.TempDir()); !errors.Is(err, secret.ErrDockerHost) {
		t.Errorf("error with TLS = %v", err)
	}
}
