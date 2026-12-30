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
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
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

// sendNtfy publishes one message: POST <url>/<topic> with the body as
// payload and metadata in headers, per the ntfy HTTP contract.
func sendNtfy(ctx context.Context, client *http.Client, cfg NtfyConfig, token string, m Message) error {
	endpoint := strings.TrimRight(cfg.URL, "/") + "/" + cfg.Topic
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(m.Body))
	if err != nil {
		return err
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
	resp, err := client.Do(req.WithContext(sendCtx))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("ntfy returned %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return nil
}
