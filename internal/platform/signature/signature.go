// Package signature signs and verifies webhook payloads with HMAC-SHA256.
// All comparisons are constant-time.
package signature

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Errors returned by verification. They are intentionally generic so
// responses do not help an attacker forge signatures.
var (
	ErrMissing   = errors.New("signature missing")
	ErrMalformed = errors.New("signature malformed")
	ErrExpired   = errors.New("signature timestamp outside tolerance")
	ErrMismatch  = errors.New("signature mismatch")
)

// DefaultTolerance bounds clock skew and replay windows for timestamped signatures.
const DefaultTolerance = 5 * time.Minute

func mac(secret []byte, parts ...[]byte) []byte {
	h := hmac.New(sha256.New, secret)
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// Sign returns a HookRelay-style header value: "t=<unix>,v1=<hex>".
// The MAC covers "<unix>.<body>".
func Sign(secret, body []byte, ts time.Time) string {
	t := strconv.FormatInt(ts.Unix(), 10)
	return "t=" + t + ",v1=" + hex.EncodeToString(mac(secret, []byte(t), []byte("."), body))
}

// VerifyTimestamped checks a "t=...,v1=..." header against any of secrets.
// Multiple v1 entries are allowed (sent during sender-side rotation).
func VerifyTimestamped(header string, body []byte, now time.Time, tolerance time.Duration, secrets ...[]byte) error {
	if header == "" {
		return ErrMissing
	}
	var ts string
	var sigs [][]byte
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return ErrMalformed
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			b, err := hex.DecodeString(v)
			if err != nil || len(b) != sha256.Size {
				return ErrMalformed
			}
			sigs = append(sigs, b)
		}
	}
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || len(sigs) == 0 {
		return ErrMalformed
	}
	if d := now.Sub(time.Unix(unix, 0)); d > tolerance || d < -tolerance {
		return ErrExpired
	}
	return match(sigs, secrets, func(s []byte) []byte { return mac(s, []byte(ts), []byte("."), body) })
}

// VerifyHex checks a hex HMAC-SHA256 of body, optionally prefixed "sha256=".
func VerifyHex(header string, body []byte, secrets ...[]byte) error {
	header = strings.TrimSpace(header)
	if header == "" {
		return ErrMissing
	}
	header = strings.TrimPrefix(header, "sha256=")
	got, err := hex.DecodeString(header)
	if err != nil || len(got) != sha256.Size {
		return ErrMalformed
	}
	return match([][]byte{got}, secrets, func(s []byte) []byte { return mac(s, body) })
}

// HexMAC returns the hex HMAC-SHA256 of body (for samples and tests).
func HexMAC(secret, body []byte) string { return hex.EncodeToString(mac(secret, body)) }

func match(sigs, secrets [][]byte, compute func([]byte) []byte) error {
	matched := false
	// Evaluate every combination so timing does not reveal which secret matched.
	for _, s := range secrets {
		if len(s) == 0 {
			continue
		}
		want := compute(s)
		for _, g := range sigs {
			if hmac.Equal(want, g) {
				matched = true
			}
		}
	}
	if matched {
		return nil
	}
	return ErrMismatch
}
