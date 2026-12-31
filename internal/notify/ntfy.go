// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package notify delivers recoverability events over ntfy: drill
// failures, RPO breaches, and one calm weekly digest. No streaks, no
// shame mechanics (design doc, "Restore Confidence Score"): silence
// means healthy, and repeated identical breach reports are
// suppressed.
package notify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/secret"
)

// NtfyConfig lives under settings key "notify.ntfy". The access token
// (if the server needs one) is stored encrypted under the secret key
// "notify.ntfy.token", never in plain settings.
type NtfyConfig struct {
	URL   string `json:"url,omitempty"` // e.g. https://ntfy.example.net
	Topic string `json:"topic,omitempty"`
}

const TokenSecretKey = "notify.ntfy.token"

type Message struct {
	Title    string   `json:"title"`
	Body     string   `json:"body"`
	Priority string   `json:"priority,omitempty"` // ntfy: min|low|default|high|max
	Tags     []string `json:"tags,omitempty"`
}

var (
	errServerURL = errors.New("the ntfy server URL is not valid (a user or a password in it must be URL-encoded)")
	errRedirect  = errors.New("the server redirects to another address; use that one as the server URL if you trust it")
)

// followSameServer follows a redirect that sends the message again to the
// same host and port, or to HTTPS on the same host. The credentials go to
// no other server.
func followSameServer(req *http.Request, via []*http.Request) error {
	from := via[len(via)-1]
	same := req.URL.Scheme == from.URL.Scheme && req.URL.Host == from.URL.Host
	upgrade := from.URL.Scheme == "http" && req.URL.Scheme == "https" && req.URL.Hostname() == from.URL.Hostname()
	if req.Method != from.Method || !same && !upgrade || len(via) > 3 {
		return http.ErrUseLastResponse
	}
	return nil
}

// ServerOrigin returns the scheme, host and port of an ntfy server URL, or
// "" when it has none.
func ServerOrigin(serverURL string) string {
	u, err := url.Parse(serverURL)
	if err != nil || !secret.ClearServer(serverURL) || u.Host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// sendNtfy publishes one message: POST <url>/<topic> with the body as
// payload and metadata in headers, per the ntfy HTTP contract.
func sendNtfy(ctx context.Context, client *http.Client, cfg NtfyConfig, token string, m Message) error {
	endpoint := strings.TrimRight(cfg.URL, "/") + "/" + cfg.Topic
	// The errors of the client quote the URL, which may hold a password.
	if !secret.ClearServer(cfg.URL) {
		return errServerURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(m.Body))
	if err != nil {
		return errServerURL
	}
	req.Header.Set("Title", m.Title)
	if m.Priority != "" {
		req.Header.Set("Priority", m.Priority)
	}
	if len(m.Tags) > 0 {
		req.Header.Set("Tags", strings.Join(m.Tags, ","))
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	sendCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c := *client
	c.CheckRedirect = followSameServer
	resp, err := c.Do(req.WithContext(sendCtx))
	if err != nil {
		if strings.Contains(err.Error(), "failed to parse Location header") {
			return errRedirect
		}
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("the ntfy server cannot be reached: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("ntfy returned %d: %w", resp.StatusCode, errRedirect)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("ntfy returned %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return nil
}
