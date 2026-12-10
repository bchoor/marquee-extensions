// Package arr is the small HTTP client the radarr, sonarr and sportarr extensions
// share: an API key in a header (never logged), JSON in and out, a slow client
// for release searches that ask every indexer live, and the upstream's own
// reason when it gives one.
package arr

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bchoor/marquee-extensions/internal/dl"
)

// Client is one server. A nil Client means the extension is not configured.
type Client struct {
	base, key, prefix string
	http, slow        *http.Client
}

// New returns nil when base or key is empty. prefix is the API root: "/api/v3" or "/api".
func New(base, key, prefix string) *Client {
	if base == "" || key == "" {
		return nil
	}
	return &Client{
		base: strings.TrimRight(base, "/"), key: key, prefix: prefix,
		http: &http.Client{Timeout: 20 * time.Second},
		// a release search asks every indexer live and can take a minute or more
		slow: &http.Client{Timeout: 150 * time.Second},
	}
}

// Up reports whether the client is configured.
func (c *Client) Up() bool { return c != nil }

// Call sends one request. body is JSON-encoded when set; out receives the JSON answer when set.
func (c *Client) Call(ctx context.Context, method, path string, body, out any, slow bool) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+c.prefix+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-Api-Key", c.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	h := c.http
	if slow {
		h = c.slow
	}
	resp, err := h.Do(req)
	if err != nil {
		return dl.E(502, "the download service did not answer")
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return dl.E(502, "the download service rejected the API key")
	}
	if resp.StatusCode >= 300 {
		return &dl.Err{Status: 502, Upstream: resp.StatusCode, Msg: "the download service: " + Reason(data, resp.StatusCode)}
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

// Reason pulls the upstream's message out of an error body: [{errorMessage}], {message}, {error} or short text.
func Reason(data []byte, status int) string {
	var list []struct {
		ErrorMessage string `json:"errorMessage"`
	}
	if json.Unmarshal(data, &list) == nil && len(list) > 0 && list[0].ErrorMessage != "" {
		return list[0].ErrorMessage
	}
	var one struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(data, &one) == nil {
		if one.Message != "" {
			return one.Message
		}
		if one.Error != "" {
			return one.Error
		}
	}
	if s := strings.TrimSpace(string(data)); s != "" && len(s) < 200 && !strings.HasPrefix(s, "<") && !strings.HasPrefix(s, "{") && !strings.HasPrefix(s, "[") {
		return s
	}
	return fmt.Sprintf("answered %d", status)
}

// Expired maps an upstream 404 on a grab to the "search expired" answer.
func Expired(err error) error {
	if e, ok := err.(*dl.Err); ok && e.Upstream == http.StatusNotFound {
		return dl.E(410, "that search expired; open the item again to search anew")
	}
	return err
}
