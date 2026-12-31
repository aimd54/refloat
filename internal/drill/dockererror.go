// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/moby/moby/client"

	"github.com/aimd54/refloat/internal/secret"
)

// dockerError is an error of the Docker client in words for the summary.
type dockerError struct {
	text string
	err  error
}

func (e *dockerError) Error() string { return e.text }
func (e *dockerError) Unwrap() error { return e.err }

// explain completes an error of the last API call: it names the runner
// whose connection failed.
func (r *DockerRunner) explain(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var netErr *net.OpError
	if client.IsErrConnectionFailed(err) || errors.As(err, &netErr) {
		text := secret.SanitizeValue(err.Error())
		if r.name != "" {
			text = fmt.Sprintf("connection to runner %q failed: %s", r.name, text)
		}
		return &dockerError{text: text, err: err}
	}
	return err
}
