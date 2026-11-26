// Package routeros calls the RouterOS REST API on a fleet of devices.
package routeros

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"time"
)

var (
	ErrBadTarget  = errors.New("invalid target")
	ErrNotAllowed = errors.New("target address is not in the allow list")
)

// HTTPError is a non-2xx answer from a device.
type HTTPError struct {
	Method, Resource string
	Status           int
	Body             string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("routeros %s %s: HTTP %d: %s", e.Method, e.Resource, e.Status, e.Body)
}

// A single DNS label: letters, digits and inner hyphens. No dots, so a client
// cannot step outside Domain.
var labelRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// Fleet turns a target name into a verified REST client.
type Fleet struct {
	Domain string         // appended to the target: "switch1" + "example.com"
	Port   string         // REST port, default "443"
	Allow  []netip.Prefix // every address the name resolves to must be inside one of these
	Roots  *x509.CertPool // extra trust anchors; nil means the system pool
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)

	hc *http.Client
}

func (f *Fleet) init() {
	if f.hc != nil {
		return
	}
	if f.Port == "" {
		f.Port = "443"
	}
	if f.Lookup == nil {
		f.Lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	f.hc = &http.Client{
		Timeout: 10 * time.Second,
		// Never follow a redirect: it could leave the allow list.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy:           nil,
			DialContext:     f.dial,
			TLSClientConfig: &tls.Config{RootCAs: f.Roots, MinVersion: tls.VersionTLS12},
		},
	}
}

// dial resolves the name itself, checks every address against the allow list,
// then connects to the address it checked. The TLS name stays the hostname.
func (f *Fleet) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ips, err := f.Lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses for %s", host)
	}
	for _, ip := range ips {
		if !f.allowed(ip) {
			return nil, fmt.Errorf("%w: %s resolves to %s", ErrNotAllowed, host, ip)
		}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, net.JoinHostPort(ips[0].Unmap().String(), port))
}

func (f *Fleet) allowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	for _, p := range f.Allow {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Client returns a client for target, authenticated as user.
func (f *Fleet) Client(target, user, pass string) (*Client, error) {
	f.init()
	if !labelRE.MatchString(target) {
		return nil, fmt.Errorf("%w: %q must be a single host name without dots", ErrBadTarget, target)
	}
	host := target + "." + strings.Trim(f.Domain, ".")
	return &Client{
		base: "https://" + net.JoinHostPort(host, f.Port) + "/rest",
		user: user, pass: pass, http: f.hc,
	}, nil
}

type Client struct {
	base, user, pass string
	http             *http.Client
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
		return &HTTPError{method, resource, resp.StatusCode, strings.TrimSpace(string(data))}
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}
