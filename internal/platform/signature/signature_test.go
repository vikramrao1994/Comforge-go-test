package signature

import (
	"errors"
	"testing"
	"time"
)

var (
	secret = []byte("whsec_test")
	body   = []byte(`{"hello":"world"}`)
	now    = time.Unix(1_700_000_000, 0)
)

func TestTimestampedRoundTrip(t *testing.T) {
	h := Sign(secret, body, now)
	if err := VerifyTimestamped(h, body, now.Add(time.Minute), DefaultTolerance, secret); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
}

func TestTimestampedRejections(t *testing.T) {
	h := Sign(secret, body, now)
	cases := []struct {
		name   string
		header string
		body   []byte
		at     time.Time
		want   error
	}{
		{"missing", "", body, now, ErrMissing},
		{"garbage", "nonsense", body, now, ErrMalformed},
		{"no v1", "t=1700000000", body, now, ErrMalformed},
		{"bad hex", "t=1700000000,v1=zz", body, now, ErrMalformed},
		{"tampered body", h, []byte(`{"hello":"mallory"}`), now, ErrMismatch},
		{"too old (replay)", h, body, now.Add(6 * time.Minute), ErrExpired},
		{"from the future", h, body, now.Add(-6 * time.Minute), ErrExpired},
	}
	for _, c := range cases {
		if err := VerifyTimestamped(c.header, c.body, c.at, DefaultTolerance, secret); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
	if err := VerifyTimestamped(h, body, now, DefaultTolerance, []byte("other")); !errors.Is(err, ErrMismatch) {
		t.Errorf("wrong secret: got %v", err)
	}
}

func TestRotationAcceptsAnyConfiguredSecret(t *testing.T) {
	old, cur := []byte("old"), []byte("new")
	if err := VerifyTimestamped(Sign(old, body, now), body, now, DefaultTolerance, cur, old); err != nil {
		t.Errorf("previous secret rejected during grace period: %v", err)
	}
	// A sender rotating on its side may include two v1 signatures.
	h := Sign(old, body, now) + ",v1=" + Sign(cur, body, now)[len("t=1700000000,v1="):]
	if err := VerifyTimestamped(h, body, now, DefaultTolerance, cur); err != nil {
		t.Errorf("multi-signature header rejected: %v", err)
	}
}

func TestVerifyHex(t *testing.T) {
	sig := HexMAC(secret, body)
	for _, h := range []string{sig, "sha256=" + sig, " sha256=" + sig + " "} {
		if err := VerifyHex(h, body, secret); err != nil {
			t.Errorf("VerifyHex(%q): %v", h, err)
		}
	}
	if err := VerifyHex(sig, []byte("x"), secret); !errors.Is(err, ErrMismatch) {
		t.Errorf("tampered body: %v", err)
	}
	if err := VerifyHex("sha256=abc", body, secret); !errors.Is(err, ErrMalformed) {
		t.Errorf("short digest: %v", err)
	}
	if err := VerifyHex(sig, body, nil); !errors.Is(err, ErrMismatch) {
		t.Errorf("empty secret must never match: %v", err)
	}
}
