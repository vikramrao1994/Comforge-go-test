package redact

import (
	"net/http"
	"strings"
	"testing"
)

func TestHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("Authorization", "Bearer abc")
	h.Set("Cookie", "session=1")
	h.Set("X-Api-Key", "k")
	h.Set("Stripe-Signature", "t=1,v1=2")
	h.Set("X-Custom-Sig", "s")
	h.Set("Content-Type", "application/json")
	got := Headers(h, "x-custom-sig")
	for _, k := range []string{"Authorization", "Cookie", "X-Api-Key", "Stripe-Signature", "X-Custom-Sig"} {
		if got[k] != Mask {
			t.Errorf("%s not redacted: %q", k, got[k])
		}
	}
	if got["Content-Type"] != "application/json" {
		t.Errorf("benign header altered: %q", got["Content-Type"])
	}
}

func TestErrorAndURL(t *testing.T) {
	msg := Error(`Post "https://user:hunter2@api.example.com/x?token=abc": Bearer eyJhbGci failed; password=letmein`)
	for _, secret := range []string{"hunter2", "eyJhbGci", "letmein", "abc\""} {
		if strings.Contains(msg, secret) {
			t.Errorf("secret %q leaked in %q", secret, msg)
		}
	}
	if u := URL("https://u:p@example.com/x?api_key=1&page=2"); strings.Contains(u, "u:p") || strings.Contains(u, "api_key=1") || !strings.Contains(u, "page=2") {
		t.Errorf("URL not redacted correctly: %s", u)
	}
	if got := Text([]byte("a\x00b\xff"), 100); got != "ab�" {
		t.Errorf("Text = %q", got)
	}
	if got := Truncate("héllo", 2); got != "h…" {
		t.Errorf("Truncate = %q", got)
	}
}
