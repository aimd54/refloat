// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"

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

var (
	apiVersion = regexp.MustCompile(`^/v\d+\.\d+/`)
	objectID   = regexp.MustCompile(`[0-9a-f]{64}`)
)

// noteRefusal remembers the call when the last answer is a proxy's refusal.
// Docker's own errors are JSON.
func (r *DockerRunner) noteRefusal(resp *http.Response) {
	if resp.StatusCode != http.StatusForbidden || resp.Request == nil ||
		strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		r.refused.Store(nil)
		return
	}
	call := resp.Request.Method + " " + objectID.ReplaceAllString(apiVersion.ReplaceAllString(resp.Request.URL.Path, "/"), "{id}")
	r.refused.Store(&call)
}

// explain completes an error of the last API call: it names the call that a
// proxy refused, or the runner whose connection failed.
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
	if call := r.refused.Load(); call != nil {
		return &dockerError{err: err, text: fmt.Sprintf("the proxy in front of %s refuses the call %s (403 Forbidden): "+
			"allow it in the proxy's settings (docs/socket-proxy.md, \"Drill plane\")", r.engine(), *call)}
	}
	return err
}

// engine names the runner's Docker engine, without credentials.
func (r *DockerRunner) engine() string {
	host := secret.SanitizeValue(r.cli.DaemonHost())
	if r.name == "" {
		return "the Docker engine at " + host
	}
	return fmt.Sprintf("the Docker engine of runner %q (%s)", r.name, host)
}
