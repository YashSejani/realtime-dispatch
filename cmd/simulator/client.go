package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// client calls the API like a phone would: it tries again when the network or the
// server fails. That's safe, because every call it makes is safe to repeat.
type client struct {
	base  string
	http  *http.Client
	stats *stats
}

func newClient(base string, s *stats) *client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = 200 // reuse connections; a new TLS handshake per call would be the bottleneck
	return &client{base: strings.TrimRight(base, "/"), stats: s, http: &http.Client{Transport: t, Timeout: 30 * time.Second}}
}

// call returns the status code and decodes a 2xx body into out. A code of 0 means
// that every try failed.
func (c *client) call(ctx context.Context, method, path, token string, body, out any, headers ...string) int {
	raw, isRaw := body.([]byte)
	if !isRaw && body != nil {
		raw, _ = json.Marshal(body)
	}
	for try := range 4 {
		if try > 0 {
			select {
			case <-ctx.Done():
				return 0
			case <-time.After(time.Duration(try) * 500 * time.Millisecond):
			}
		}
		code, err := c.once(ctx, method, path, token, raw, out, headers)
		if ctx.Err() != nil {
			return 0
		}
		if err == nil && code < 500 {
			return code
		}
		problem := fmt.Sprintf("HTTP %d", code)
		if err != nil {
			problem = "network error"
		}
		c.stats.failure(method + " " + route(path) + ": " + problem)
	}
	return 0
}

func (c *client) once(ctx context.Context, method, path, token string, body []byte, out any, headers []string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	start := time.Now()
	res, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, err
	}
	c.stats.request(time.Since(start))
	if out != nil && res.StatusCode < 300 {
		return res.StatusCode, json.Unmarshal(b, out)
	}
	return res.StatusCode, nil
}

// route replaces ids in a path, so that failures of the same kind are counted together.
func route(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if len(p) == 36 {
			parts[i] = "{id}"
		}
	}
	return strings.Join(parts, "/")
}
