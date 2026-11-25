// Package routeros is a minimal client for the RouterOS REST API.
package routeros

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Client struct {
	base string
	user string
	pass string
	http *http.Client
}

// New returns a client for baseURL (for example "http://10.0.20.1/rest").
// For https URLs, insecureTLS skips certificate verification, which is only
// reasonable for a router's own self-signed certificate on a private link.
func New(baseURL, user, pass string, insecureTLS bool) *Client {
	tr := &http.Transport{}
	if insecureTLS {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec
	}
	return &Client{
		base: strings.TrimRight(baseURL, "/"),
		user: user,
		pass: pass,
		http: &http.Client{Transport: tr, Timeout: 10 * time.Second},
	}
}

// Get fetches a singleton resource such as "system/identity" as a JSON object.
func (c *Client) Get(ctx context.Context, resource string) (map[string]any, error) {
	var out map[string]any
	if err := c.do(ctx, http.MethodGet, resource, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Set updates fields on a singleton resource. RouterOS REST has no PATCH for
// singletons (PATCH needs an item id), so this calls POST <resource>/set.
func (c *Client) Set(ctx context.Context, resource string, fields map[string]any) error {
	return c.do(ctx, http.MethodPost, strings.TrimRight(resource, "/")+"/set", fields, nil)
}

func (c *Client) do(ctx context.Context, method, resource string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/"+strings.TrimLeft(resource, "/"), rd)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.user, c.pass)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("routeros %s %s: %s: %s", method, resource, resp.Status, strings.TrimSpace(string(data)))
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}
