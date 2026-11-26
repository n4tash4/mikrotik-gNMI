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
		host: host, port: f.Port, lookup: f.Lookup, allow: f.allowed,
	}, nil
}

type Client struct {
	base, user, pass string
	http             *http.Client
	host, port       string
	lookup           func(ctx context.Context, host string) ([]netip.Addr, error)
	allow            func(netip.Addr) bool
}

// Addrs returns the addresses the device is reached at, and the address it
// sees the agent at. The source is a best effort: it comes from a UDP "dial"
// that sends no packet, and is left out when the system cannot say.
func (c *Client) Addrs(ctx context.Context) ([]netip.Addr, error) {
	if c.lookup == nil {
		return nil, errors.New("no resolver for the device name")
	}
	ips, err := c.lookup(ctx, c.host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no addresses for %s", c.host)
	}
	out := make([]netip.Addr, 0, len(ips)+1)
	for _, ip := range ips {
		out = append(out, ip.Unmap())
	}
	if src, ok := c.Source(ctx, out[0]); ok {
		out = append(out, src)
	}
	return out, nil
}

// Source returns the local address the system uses to reach dst.
func (c *Client) Source(ctx context.Context, dst netip.Addr) (netip.Addr, bool) {
	if c.allow != nil && !c.allow(dst) {
		return netip.Addr{}, false
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp", net.JoinHostPort(dst.String(), c.port))
	if err != nil {
		return netip.Addr{}, false
	}
	defer conn.Close()
	ua, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return netip.Addr{}, false
	}
	a, ok := netip.AddrFromSlice(ua.IP)
	return a.Unmap(), ok && !a.IsUnspecified()
}

// Row is one RouterOS record. Values are strings, as the REST API returns them.
type Row = map[string]any

// Rows fetches a resource. A list resource ("interface") gives one Row per
// record. A singleton ("system/identity") gives a single Row.
func (c *Client) Rows(ctx context.Context, resource string) ([]Row, error) {
	var raw any
	if err := c.do(ctx, http.MethodGet, resource, nil, &raw); err != nil {
		return nil, err
	}
	switch v := raw.(type) {
	case []any:
		rows := make([]Row, 0, len(v))
		for _, e := range v {
			if r, ok := e.(map[string]any); ok {
				rows = append(rows, r)
			}
		}
		return rows, nil
	case map[string]any:
		return []Row{v}, nil
	}
	return nil, fmt.Errorf("routeros GET %s: unexpected JSON %T", resource, raw)
}

// SetSingleton updates fields on a singleton resource. RouterOS REST has no
// PATCH for singletons (PATCH needs an item id), so this calls POST <resource>/set.
func (c *Client) SetSingleton(ctx context.Context, resource string, fields map[string]any) error {
	return c.do(ctx, http.MethodPost, strings.TrimRight(resource, "/")+"/set", fields, nil)
}

// A RouterOS record id is "*" and hex digits. RouterOS refuses the "*" when it
// is percent-encoded, so the id goes into the URL as it is, after this check.
var recordID = regexp.MustCompile(`^\*[0-9A-Fa-f]+$`)

// PatchItem updates fields on one record of a list resource, by its .id.
func (c *Client) PatchItem(ctx context.Context, resource, id string, fields map[string]any) error {
	if !recordID.MatchString(id) {
		return fmt.Errorf("routeros: %q is not a record id", id)
	}
	return c.do(ctx, http.MethodPatch, strings.TrimRight(resource, "/")+"/"+id, fields, nil)
}

// Create adds a record to a list resource (REST PUT) and returns it with its .id.
func (c *Client) Create(ctx context.Context, resource string, fields map[string]any) (Row, error) {
	var out Row
	if err := c.do(ctx, http.MethodPut, strings.TrimRight(resource, "/"), fields, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Remove deletes one record of a list resource (REST DELETE).
func (c *Client) Remove(ctx context.Context, resource, id string) error {
	if !recordID.MatchString(id) {
		return fmt.Errorf("routeros: %q is not a record id", id)
	}
	return c.do(ctx, http.MethodDelete, strings.TrimRight(resource, "/")+"/"+id, nil, nil)
}

// Command runs a console command through REST POST, for example "ping" or
// "tool/traceroute", and returns the rows it printed.
func (c *Client) Command(ctx context.Context, command string, args map[string]any) ([]Row, error) {
	var raw any
	if args == nil {
		args = map[string]any{}
	}
	if err := c.do(ctx, http.MethodPost, command, args, &raw); err != nil {
		return nil, err
	}
	switch v := raw.(type) {
	case []any:
		rows := make([]Row, 0, len(v))
		for _, e := range v {
			if r, ok := e.(map[string]any); ok {
				rows = append(rows, r)
			}
		}
		return rows, nil
	case map[string]any:
		return []Row{v}, nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("routeros POST %s: unexpected JSON %T", command, raw)
}

// IsMissing reports whether err means the device has no such resource, for
// example a package that is not installed.
func IsMissing(err error) bool {
	var he *HTTPError
	if !errors.As(err, &he) {
		return false
	}
	return he.Status == http.StatusNotFound ||
		(he.Status == http.StatusBadRequest && strings.Contains(he.Body, "no such command"))
}

// DefaultTimeout bounds a REST call whose context has no deadline.
const DefaultTimeout = 10 * time.Second

func (c *Client) do(ctx context.Context, method, resource string, body, out any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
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
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}
