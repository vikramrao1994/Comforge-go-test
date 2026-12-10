// Package redact removes sensitive values from headers, URLs, error messages
// and log attributes before they are stored, logged or displayed.
package redact

import (
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Mask replaces sensitive values.
const Mask = "[REDACTED]"

var sensitiveWords = []string{
	"authorization", "cookie", "token", "secret", "password", "passwd",
	"signature", "api-key", "apikey", "api_key", "x-api-key", "session", "credential", "private",
}

// IsSensitiveName reports whether a header, field or attribute name likely
// carries a credential.
func IsSensitiveName(name string) bool {
	n := strings.ToLower(name)
	for _, w := range sensitiveWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// Headers flattens h, masking sensitive values. extra names are also masked.
func Headers(h http.Header, extra ...string) map[string]string {
	mask := map[string]bool{}
	for _, e := range extra {
		mask[http.CanonicalHeaderKey(e)] = true
	}
	out := make(map[string]string, len(h))
	for k, vs := range h {
		ck := http.CanonicalHeaderKey(k)
		if mask[ck] || IsSensitiveName(ck) {
			out[ck] = Mask
			continue
		}
		out[ck] = Truncate(strings.Join(vs, ", "), 512)
	}
	return out
}

// URL strips userinfo and masks sensitive query parameter values.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "[invalid url]"
	}
	if u.User != nil {
		u.User = url.User(Mask)
	}
	q := u.Query()
	changed := false
	for k := range q {
		if IsSensitiveName(k) || strings.EqualFold(k, "key") || strings.EqualFold(k, "sig") {
			q.Set(k, Mask)
			changed = true
		}
	}
	if changed {
		u.RawQuery = q.Encode()
	}
	return u.String()
}

var (
	reURLCreds = regexp.MustCompile(`(?i)(https?://)[^/\s:@]+:[^/\s@]+@`)
	reBearer   = regexp.MustCompile(`(?i)(bearer|basic)\s+[A-Za-z0-9._~+/=-]+`)
	reKV       = regexp.MustCompile(`(?i)((?:token|secret|password|api[_-]?key|signature)["']?\s*[:=]\s*["']?)[^\s"'&,;]+`)
)

// Error sanitizes an error message for storage and display: it removes
// credentials embedded in URLs and obvious key=value secrets, and bounds its
// length.
func Error(msg string) string {
	msg = reURLCreds.ReplaceAllString(msg, "${1}"+Mask+"@")
	msg = reBearer.ReplaceAllString(msg, "${1} "+Mask)
	msg = reKV.ReplaceAllString(msg, "${1}"+Mask)
	return Truncate(msg, 1024)
}

// Truncate shortens s to at most n bytes on a rune boundary, marking the cut.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// Text makes arbitrary bytes safe to store as display text: invalid UTF-8 is
// replaced and NUL bytes (rejected by PostgreSQL text) are removed.
func Text(b []byte, n int) string {
	s := strings.ToValidUTF8(string(b), "�")
	s = strings.ReplaceAll(s, "\x00", "")
	return Truncate(s, n)
}

// ReplaceAttr is a slog.HandlerOptions.ReplaceAttr that masks attributes
// whose keys look sensitive.
func ReplaceAttr(_ []string, a slog.Attr) slog.Attr {
	if IsSensitiveName(a.Key) && a.Value.Kind() != slog.KindGroup {
		return slog.String(a.Key, Mask)
	}
	return a
}
