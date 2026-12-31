// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	requestTimeout = 60 * time.Second
	pageSize       = 250
	// maxBody bounds one answer; a page over it is an error.
	maxBody = 128 << 20
	// These bound one list; a list over any of them is an error.
	maxPages     = 1000
	maxItems     = 100_000
	maxListBytes = 256 << 20
	// maxMessage bounds what an error repeats of the server's words.
	maxMessage = 300
)

// Resource is one kind of object in the API, by its plural name. Group is
// empty for the core API.
type Resource struct {
	Group, Version, Plural string
}

// String names the resource as RBAC rules and kubectl do.
func (r Resource) String() string {
	if r.Group == "" {
		return r.Plural
	}
	return r.Plural + "." + r.Group
}

// StatusError is an answer of the API server other than success.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("the API server answered %d", e.Code)
	}
	return fmt.Sprintf("the API server answered %d: %s", e.Code, e.Message)
}

// IsNotFound reports whether err is a 404 of the API server.
func IsNotFound(err error) bool {
	var status *StatusError
	return errors.As(err, &status) && status.Code == http.StatusNotFound
}

// Client reads from one API server.
type Client struct {
	server     string
	token      string
	warnings   []string
	unverified bool
	http       *http.Client
}

// NewClient returns a client for cfg. It sends nothing yet.
func NewClient(cfg Config) (*Client, error) {
	proxy := http.ProxyFromEnvironment
	if cfg.ProxyURL != "" {
		u, err := url.Parse(cfg.ProxyURL)
		if err != nil || u.Host == "" {
			return nil, errors.New("proxy-url is not an address")
		}
		proxy = http.ProxyURL(u)
	}
	return &Client{
		server:     cfg.Server,
		token:      cfg.Token,
		warnings:   cfg.Warnings,
		unverified: cfg.Unverified,
		http: &http.Client{
			Timeout: requestTimeout,
			Transport: &http.Transport{
				Proxy:               proxy,
				TLSClientConfig:     cfg.TLS,
				TLSHandshakeTimeout: 15 * time.Second,
				ForceAttemptHTTP2:   true,
			},
			// A redirect would take the credentials to another address.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Warnings say what is weak about the connection.
func (c *Client) Warnings() []string { return c.warnings }

// Verified reports whether the server had to prove who it is.
func (c *Client) Verified() bool { return !c.unverified }

// identity is what every object of the API carries.
type identity struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
}

// Get reads one object. namespace is empty for cluster-wide resources. An
// answer that is not the object asked for is an error.
func Get[T any](ctx context.Context, c *Client, r Resource, namespace, name string) (T, error) {
	var out, none T
	if name == "" {
		// Without a name the address is that of the whole list.
		return none, fmt.Errorf("get %s: no name given", r)
	}
	var raw json.RawMessage
	if _, err := c.read(ctx, address(r, namespace, name), nil, &raw); err != nil {
		return none, err
	}
	var id identity
	if err := errors.Join(json.Unmarshal(raw, &id), json.Unmarshal(raw, &out)); err != nil {
		return none, c.clean(err)
	}
	if id.Metadata.Name != name || id.Metadata.Namespace != namespace {
		return none, fmt.Errorf("get %s: the answer is not the object asked for", r)
	}
	return out, nil
}

// List reads every object of a resource in a namespace that carries the
// labels of selector (all when empty), page by page. On an error it
// returns no object, never a part of the list.
func List[T any](ctx context.Context, c *Client, r Resource, namespace, selector string) ([]T, error) {
	items := []T{}
	query := url.Values{"limit": {strconv.Itoa(pageSize)}}
	if selector != "" {
		query.Set("labelSelector", selector)
	}
	size := 0
	for range maxPages {
		var page struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Continue  string `json:"continue"`
				Remaining int64  `json:"remainingItemCount"`
			} `json:"metadata"`
			Items []json.RawMessage `json:"items"`
		}
		n, err := c.read(ctx, address(r, namespace, ""), query, &page)
		if err != nil {
			return nil, err
		}
		if !strings.HasSuffix(page.Kind, "List") || page.Items == nil {
			return nil, fmt.Errorf("list %s: the answer is not a list", r)
		}
		if len(items)+len(page.Items) > maxItems {
			return nil, fmt.Errorf("list %s: over %d objects", r, maxItems)
		}
		if size += n; size > maxListBytes {
			return nil, fmt.Errorf("list %s: over %d MiB", r, maxListBytes>>20)
		}
		for _, raw := range page.Items {
			var id identity
			var item T
			if err := errors.Join(json.Unmarshal(raw, &id), json.Unmarshal(raw, &item)); err != nil {
				return nil, c.clean(err)
			}
			if id.Metadata.Name == "" || id.Metadata.Namespace != namespace {
				return nil, fmt.Errorf("list %s: the answer holds an object that was not asked for", r)
			}
			items = append(items, item)
		}
		if page.Metadata.Continue == "" {
			if page.Metadata.Remaining > 0 {
				return nil, fmt.Errorf("list %s: the server stopped before the end", r)
			}
			return items, nil
		}
		query.Set("continue", page.Metadata.Continue)
	}
	return nil, fmt.Errorf("list %s: over %d pages", r, maxPages)
}

func address(r Resource, namespace, name string) string {
	parts := []string{"api", r.Version}
	if r.Group != "" {
		parts = []string{"apis", r.Group, r.Version}
	}
	if namespace != "" {
		parts = append(parts, "namespaces", url.PathEscape(namespace))
	}
	parts = append(parts, r.Plural)
	if name != "" {
		parts = append(parts, url.PathEscape(name))
	}
	return "/" + strings.Join(parts, "/")
}

// read decodes the answer to one GET into out, and returns its size.
func (c *Client) read(ctx context.Context, address string, query url.Values, out any) (int, error) {
	n, err := c.fetch(ctx, address, query, out)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return 0, errors.New("the time limit of the run passed")
	}
	return n, c.clean(err)
}

// clean removes the client's own token from an error, since a server can
// echo it, and bounds the text.
func (c *Client) clean(err error) error {
	if err == nil {
		return nil
	}
	var status *StatusError
	if errors.As(err, &status) {
		return &StatusError{Code: status.Code, Message: c.cleanText(status.Message)}
	}
	return errors.New(c.cleanText(err.Error()))
}

func (c *Client) cleanText(text string) string {
	if c.token != "" {
		text = strings.ReplaceAll(text, c.token, "[token]")
	}
	if runes := []rune(text); len(runes) > maxMessage {
		text = string(runes[:maxMessage]) + "..."
	}
	return text
}

func (c *Client) fetch(ctx context.Context, address string, query url.Values, out any) (int, error) {
	target := c.server + address
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "refloat")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return 0, fmt.Errorf("read the answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var status struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &status) // a proxy may answer without JSON
		return 0, &StatusError{Code: resp.StatusCode, Message: status.Message}
	}
	if len(body) > maxBody {
		return 0, fmt.Errorf("the answer is over %d MiB", maxBody>>20)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return 0, fmt.Errorf("the answer is not the expected JSON: %w", err)
	}
	return len(body), nil
}
