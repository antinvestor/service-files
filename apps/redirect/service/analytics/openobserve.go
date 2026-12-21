// Package analytics ships redirect click and probe events to OpenObserve.
// Sends are synchronous and use the HTTP client injected at construction.
// A nil Client is a no-op so local dev can leave the base URL blank.
package analytics

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Client posts one event at a time. It does not buffer or schedule flushes.
type Client struct {
	baseURL  string
	org      string
	username string
	password string
	http     *http.Client
}

type Config struct {
	BaseURL  string
	Org      string
	Username string
	Password string
}

// New returns a Client. Nil when cfg.BaseURL is empty or httpClient is nil.
func New(cfg Config, httpClient *http.Client) *Client {
	if strings.TrimSpace(cfg.BaseURL) == "" || httpClient == nil {
		return nil
	}
	if cfg.Org == "" {
		cfg.Org = "default"
	}
	return &Client{
		baseURL:  strings.TrimRight(cfg.BaseURL, "/"),
		org:      cfg.Org,
		username: cfg.Username,
		password: cfg.Password,
		http:     httpClient,
	}
}

// Send posts one event. The caller's context and the client's timeout bound it.
func (c *Client) Send(ctx context.Context, stream string, event map[string]any) error {
	if c == nil || stream == "" || len(event) == 0 {
		return nil
	}
	if _, ok := event["_timestamp"]; !ok {
		event["_timestamp"] = time.Now().UnixMicro()
	}
	body, err := json.Marshal([]map[string]any{event})
	if err != nil {
		return fmt.Errorf("analytics: marshal event: %w", err)
	}
	url := fmt.Sprintf("%s/api/%s/%s/_json", c.baseURL, c.org, stream)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("analytics: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.username != "" {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("analytics: do %s: %w", stream, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("analytics: %s status %d", stream, resp.StatusCode)
	}
	return nil
}

// Close is a no-op. The client holds no background work.
func (c *Client) Close(context.Context) error { return nil }
