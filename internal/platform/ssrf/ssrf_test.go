package ssrf

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestAllowedAddr(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.1.2.3", "::1", "10.0.0.1", "172.16.5.4", "192.168.1.1", "169.254.169.254",
		"0.0.0.0", "100.64.0.1", "fd00::1", "fe80::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"224.0.0.1", "255.255.255.255", "198.18.0.1", "64:ff9b::a00:1", "2002:a00:1::1", "::",
	}
	allowed := []string{"93.184.216.34", "1.1.1.1", "2606:4700:4700::1111", "8.8.8.8"}
	var p Policy
	for _, s := range blocked {
		if p.AllowedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s should be blocked", s)
		}
	}
	for _, s := range allowed {
		if !p.AllowedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
	dev := Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	if !dev.AllowedAddr(netip.MustParseAddr("127.0.0.1")) || dev.AllowedAddr(netip.MustParseAddr("10.0.0.1")) {
		t.Error("explicit exception must allow only the listed range")
	}
}

type fakeResolver map[string][]netip.Addr

func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	return f[host], nil
}

func TestCheckURLResolvesHostnames(t *testing.T) {
	r := fakeResolver{
		"public.example":   {netip.MustParseAddr("93.184.216.34")},
		"internal.example": {netip.MustParseAddr("10.1.2.3")},
		// A host with one public and one private record must be rejected.
		"mixed.example": {netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("127.0.0.1")},
	}
	var p Policy
	ctx := context.Background()
	if err := p.CheckURL(ctx, r, "https://public.example/x"); err != nil {
		t.Errorf("public host rejected: %v", err)
	}
	for _, u := range []string{"https://internal.example/", "https://mixed.example/", "http://127.0.0.1:8080/", "http://[::1]/", "http://169.254.169.254/latest/meta-data"} {
		if err := p.CheckURL(ctx, r, u); !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: expected ErrBlocked, got %v", u, err)
		}
	}
}

// The dialer must block at connect time, even if the URL passed validation
// earlier (DNS rebinding) — here, a loopback test server.
func TestClientBlocksLoopbackAtDialTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, err := Policy{}.NewClient(2 * time.Second).Get(srv.URL)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("expected ErrBlocked, got %v", err)
	}
	allow := Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	resp, err := allow.NewClient(2 * time.Second).Get(srv.URL)
	if err != nil {
		t.Fatalf("explicitly allowed loopback failed: %v", err)
	}
	resp.Body.Close()
}

// Redirects must not be followed: a public endpoint could otherwise bounce
// the request to an internal address.
func TestClientDoesNotFollowRedirects(t *testing.T) {
	hit := false
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer internal.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL, http.StatusFound)
	}))
	defer redirector.Close()
	allow := Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	resp, err := allow.NewClient(2 * time.Second).Get(redirector.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || hit {
		t.Fatalf("redirect was followed (status %d, hit=%v)", resp.StatusCode, hit)
	}
}

func TestClientIgnoresEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	tr := Policy{}.NewClient(time.Second).Transport.(*http.Transport)
	if tr.Proxy != nil {
		t.Fatal("transport must not use environment proxies")
	}
}

func TestParseCIDRs(t *testing.T) {
	got, err := ParseCIDRs(" 10.0.0.0/8, 127.0.0.1 ,::1")
	if err != nil || len(got) != 3 || got[1].Bits() != 32 {
		t.Fatalf("ParseCIDRs = %v, %v", got, err)
	}
	if _, err := ParseCIDRs("nope"); err == nil {
		t.Error("invalid CIDR accepted")
	}
}
