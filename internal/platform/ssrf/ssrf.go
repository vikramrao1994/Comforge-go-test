// Package ssrf builds HTTP clients that refuse to connect to private,
// loopback, link-local and other non-public addresses.
//
// The check runs in the dialer's Control hook, i.e. against the IP address
// actually being connected to after DNS resolution. This defeats DNS
// rebinding (a hostname that resolves to a public IP at validation time and a
// private one at delivery time). Redirects are never followed and
// environment proxies are ignored, so neither can be used to bypass the check.
package ssrf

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
	"syscall"
	"time"
)

// ErrBlocked is returned (wrapped) when a destination address is not allowed.
var ErrBlocked = errors.New("destination address is not allowed")

// Extra non-public ranges not covered by netip.Addr predicates.
var blockedPrefixes = mustPrefixes(
	"0.0.0.0/8",          // "this" network
	"100.64.0.0/10",      // carrier-grade NAT
	"192.0.0.0/24",       // IETF protocol assignments
	"192.0.2.0/24",       // TEST-NET-1
	"198.18.0.0/15",      // benchmarking
	"198.51.100.0/24",    // TEST-NET-2
	"203.0.113.0/24",     // TEST-NET-3
	"240.0.0.0/4",        // reserved
	"255.255.255.255/32", // broadcast
	"64:ff9b::/96",       // NAT64 (may embed private IPv4)
	"64:ff9b:1::/48",     // local-use NAT64
	"100::/64",           // discard-only
	"2001::/23",          // IETF protocol assignments (incl. Teredo)
	"2001:db8::/32",      // documentation
	"2002::/16",          // 6to4 (may embed private IPv4)
	"fec0::/10",          // deprecated site-local
)

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// Policy decides which addresses outbound requests may reach.
type Policy struct {
	// Allowed lists ranges exempt from blocking (explicit local-development or
	// internal-network exceptions). Empty by default.
	Allowed []netip.Prefix
}

// ParseCIDRs parses a comma-separated list of CIDRs or bare IPs.
func ParseCIDRs(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, "/") {
			a, err := netip.ParseAddr(part)
			if err != nil {
				return nil, fmt.Errorf("invalid address %q", part)
			}
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, fmt.Errorf("invalid CIDR %q", part)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

// Allowed reports whether addr may be connected to.
func (p Policy) AllowedAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, pre := range p.Allowed {
		if pre.Contains(addr) {
			return true
		}
	}
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		// Covers loopback, link-local (incl. 169.254.169.254 metadata),
		// multicast, unspecified and RFC 1918 / fc00::/7.
		return false
	}
	for _, pre := range blockedPrefixes {
		if pre.Contains(addr) {
			return false
		}
	}
	return true
}

func (p Policy) control(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrBlocked, address)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !p.AllowedAddr(addr) {
		return fmt.Errorf("%w: %s", ErrBlocked, host)
	}
	return nil
}

// Resolver looks up host addresses (net.DefaultResolver satisfies it).
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// CheckURL validates that every address the URL's host currently resolves to
// is allowed. It gives early feedback when a destination is saved; the dialer
// enforces the policy again on every connection.
func (p Policy) CheckURL(ctx context.Context, r Resolver, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	host := u.Hostname()
	if a, err := netip.ParseAddr(host); err == nil {
		if !p.AllowedAddr(a) {
			return fmt.Errorf("%w: %s", ErrBlocked, host)
		}
		return nil
	}
	if r == nil {
		r = net.DefaultResolver
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("could not resolve %s", host)
	}
	for _, a := range addrs {
		if !p.AllowedAddr(a) {
			return fmt.Errorf("%w: %s resolves to %s", ErrBlocked, host, a)
		}
	}
	return nil
}

// NewClient returns an HTTP client enforcing p. Callers should set per-request
// timeouts via context; timeout here is an upper bound.
func (p Policy) NewClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: p.control}
	tr := &http.Transport{
		Proxy:                 nil, // never use environment proxies
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          200,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: timeout,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // never follow redirects
		},
	}
}
