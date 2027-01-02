// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package dockertest holds helpers for tests that use a Docker daemon.
package dockertest

import (
	"context"
	"time"

	"github.com/moby/moby/client"
)

const pullAttempts = 3

// Pull pulls an image, trying again when the registry or the network fails.
func Pull(ctx context.Context, cli *client.Client, ref string) error {
	return pull(ctx, cli, ref, 5*time.Second)
}

func pull(ctx context.Context, cli *client.Client, ref string, wait time.Duration) error {
	for attempt := 1; ; attempt++ {
		err := pullOnce(ctx, cli, ref)
		if err == nil || attempt == pullAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

func pullOnce(ctx context.Context, cli *client.Client, ref string) error {
	rc, err := cli.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return err
	}
	defer rc.Close()
	return rc.Wait(ctx)
}
