package web

import (
	"net/url"
	"testing"
)

func TestSafeNextPreventsOpenRedirects(t *testing.T) {
	cases := map[string]string{
		"/events?status=failed": "/events?status=failed",
		"":                      "/",
		"https://evil.example":  "/",
		"//evil.example":        "/",
		"/\\evil.example":       "/",
		"javascript:alert(1)":   "/",
		"/ok\r\nSet-Cookie: x":  "/",
	}
	for in, want := range cases {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNiceMaxGivesEvenTicks(t *testing.T) {
	for n, want := range map[int]int{0: 4, 3: 4, 5: 8, 9: 20, 40: 40, 45: 80, 90: 200, 1001: 2000} {
		if got := niceMax(n); got != want {
			t.Errorf("niceMax(%d) = %d, want %d", n, got, want)
		}
		if niceMax(n)%4 != 0 || niceMax(n) < n {
			t.Errorf("niceMax(%d) = %d is not a multiple of 4 ≥ n", n, niceMax(n))
		}
	}
}

func TestQueryWithResetsPage(t *testing.T) {
	q := url.Values{"status": {"failed"}, "page": {"3"}}
	if got := queryWith(q, "source", "2"); got != "?source=2&status=failed" {
		t.Errorf("got %s", got)
	}
	if got := queryWith(q, "page", "4"); got != "?page=4&status=failed" {
		t.Errorf("got %s", got)
	}
	if got := queryWith(q, "status", ""); got != "?" {
		t.Errorf("got %s", got)
	}
}

func TestFormatting(t *testing.T) {
	if fmtNum(1234567) != "1,234,567" || fmtNum(-1000) != "-1,000" || fmtNum(12) != "12" {
		t.Error("fmtNum")
	}
	if pct(-1) != "—" || pct(0.5) != "50.0%" || pct(0.9999) != "99.9%" {
		t.Error("pct")
	}
	if fmtMS(1500.0) != "1.50 s" || fmtMS(12) != "12 ms" {
		t.Error("fmtMS")
	}
}
