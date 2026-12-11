package webhooks

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const maxURLLength = 2048

// DestinationError explains why a webhook destination was refused.
type DestinationError struct {
	Code    string
	Message string
}

func (e *DestinationError) Error() string { return e.Message }

func destErr(code, format string, args ...any) error {
	return &DestinationError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// parseDestination validates a configured URL. approved is the host:port the
// owner approved for private or plain-HTTP delivery ("" for none).
func parseDestination(raw, approved string) (*url.URL, error) {
	if len(raw) > maxURLLength {
		return nil, destErr("invalid_url", "the URL is longer than %d characters", maxURLLength)
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.Opaque != "" {
		return nil, destErr("invalid_url", "enter a complete http or https URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return nil, destErr("invalid_url", "only https and http URLs are supported")
	}
	if u.User != nil {
		return nil, destErr("invalid_url", "credentials in the URL are not allowed; use the signing secret to authenticate deliveries")
	}
	if u.Fragment != "" {
		return nil, destErr("invalid_url", "URL fragments are not allowed")
	}
	if u.Hostname() == "" {
		return nil, destErr("invalid_url", "the URL has no host")
	}
	u.Scheme = scheme
	if scheme == "http" && approved != hostPort(u) {
		return nil, destErr("approval_required", "plain http is only allowed for an approved private-network destination")
	}
	return u, nil
}

// hostPort returns the normalized host:port of u.
func hostPort(u *url.URL) string {
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

var (
	cgnat       = netip.MustParsePrefix("100.64.0.0/10")
	thisNet     = netip.MustParsePrefix("0.0.0.0/8")
	reserved4   = netip.MustParsePrefix("240.0.0.0/4")
	ietf4       = netip.MustParsePrefix("192.0.0.0/24")
	benchmark4  = netip.MustParsePrefix("198.18.0.0/15")
	doc4a       = netip.MustParsePrefix("192.0.2.0/24")
	doc4b       = netip.MustParsePrefix("198.51.100.0/24")
	doc4c       = netip.MustParsePrefix("203.0.113.0/24")
	sixToFour   = netip.MustParsePrefix("2002::/16")
	teredo      = netip.MustParsePrefix("2001::/32")
	nat64       = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local  = netip.MustParsePrefix("64:ff9b:1::/48")
	discard6    = netip.MustParsePrefix("100::/64")
	doc6        = netip.MustParsePrefix("2001:db8::/32")
	siteLocal6  = netip.MustParsePrefix("fec0::/10")
	errDenied   = errors.New("destination address is not allowed")
	errPrivate  = errors.New("destination address is private")
	errNoTarget = errors.New("no usable destination address")
)

// classify returns nil for a public address, errPrivate for a private,
// loopback, or carrier-grade NAT address, and errDenied for addresses that
// are never valid webhook destinations.
func classify(ip netip.Addr) error {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.Zone() != "" {
		return errDenied
	}
	if ip.Is6() {
		switch {
		case sixToFour.Contains(ip), teredo.Contains(ip), discard6.Contains(ip), doc6.Contains(ip), siteLocal6.Contains(ip):
			return errDenied
		case nat64.Contains(ip):
			raw := ip.As16()
			return classify(netip.AddrFrom4([4]byte{raw[12], raw[13], raw[14], raw[15]}))
		case nat64Local.Contains(ip):
			return errPrivate
		}
	}
	switch {
	case ip.IsUnspecified(), ip.IsMulticast(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast():
		return errDenied
	}
	if ip.Is4() {
		for _, p := range []netip.Prefix{thisNet, reserved4, ietf4, benchmark4, doc4a, doc4b, doc4c} {
			if p.Contains(ip) {
				return errDenied
			}
		}
		if ip == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
			return errDenied
		}
		if cgnat.Contains(ip) {
			return errPrivate
		}
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		return errPrivate
	}
	if !ip.IsGlobalUnicast() {
		return errDenied
	}
	return nil
}

// resolver is the subset of net.Resolver used by the dialer.
type resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// dialer connects only to validated addresses and pins the validated address
// for the connection so a second DNS answer cannot redirect it.
type dialer struct {
	resolver resolver
	// allowPrivate permits private, loopback, and CGNAT addresses. A dialer
	// serves exactly one delivery request, whose destination the owner
	// approved; redirects are never followed.
	allowPrivate bool
	dial         func(ctx context.Context, network, address string) (net.Conn, error)
}

func (d *dialer) addresses(ctx context.Context, hostport string) ([]netip.AddrPort, error) {
	host, portText, err := net.SplitHostPort(hostport)
	if err != nil {
		return nil, destErr("invalid_url", "invalid destination address")
	}
	port, err := netip.ParseAddrPort(net.JoinHostPort("0.0.0.0", portText))
	if err != nil {
		return nil, destErr("invalid_url", "invalid destination port")
	}
	var ips []netip.Addr
	if literal, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{literal}
	} else {
		lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ips, err = d.resolver.LookupNetIP(lookupCtx, "ip", host)
		cancel()
		if err != nil || len(ips) == 0 {
			return nil, destErr("dns_failure", "the destination host name could not be resolved")
		}
	}
	private := d.allowPrivate
	var out []netip.AddrPort
	sawPrivate := false
	for _, ip := range ips {
		switch classify(ip) {
		case nil:
			out = append(out, netip.AddrPortFrom(ip.Unmap(), port.Port()))
		case errPrivate:
			sawPrivate = true
			if private {
				out = append(out, netip.AddrPortFrom(ip.Unmap(), port.Port()))
			}
		}
	}
	if len(out) == 0 {
		if sawPrivate {
			return nil, destErr("destination_private", "the destination resolves to a private-network address; approve this destination explicitly to allow it")
		}
		return nil, destErr("destination_denied", "the destination resolves only to addresses that cannot receive webhooks")
	}
	return out, nil
}

// DialContext implements http.Transport.DialContext.
func (d *dialer) DialContext(ctx context.Context, network, hostport string) (net.Conn, error) {
	addrs, err := d.addresses(ctx, hostport)
	if err != nil {
		return nil, err
	}
	var last error = errNoTarget
	for _, addr := range addrs {
		conn, err := d.dial(ctx, "tcp", addr.String())
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

// newHTTPClient returns a client that never follows redirects, ignores proxy
// settings, and dials only validated addresses.
func newHTTPClient(d *dialer, timeout time.Duration) *http.Client {
	if d.dial == nil {
		netDialer := &net.Dialer{Timeout: 10 * time.Second}
		d.dial = netDialer.DialContext
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            d.DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    10 * time.Second,
		ResponseHeaderTimeout:  timeout,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 16 << 10,
		ForceAttemptHTTP2:      true,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
