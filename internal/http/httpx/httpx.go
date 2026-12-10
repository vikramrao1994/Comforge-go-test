// Package httpx holds HTTP middleware and helpers shared by HookRelay's
// transports: request IDs, structured access logs, panic recovery, security
// headers, client IP resolution, rate limiting and authentication context.
package httpx

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/metrics"
	"github.com/vikramrao1994/hookrelay/internal/platform/ratelimit"
)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keyPrincipal
	keyClientIP
	keyLogger
)

// RequestIDHeader carries the correlation id.
const RequestIDHeader = "X-Request-Id"

// RequestID returns the request's correlation id.
func RequestID(ctx context.Context) string {
	s, _ := ctx.Value(keyRequestID).(string)
	return s
}

// Principal returns the authenticated actor, or nil.
func Principal(ctx context.Context) *domain.Principal {
	p, _ := ctx.Value(keyPrincipal).(*domain.Principal)
	return p
}

// WithPrincipal stores the actor in ctx.
func WithPrincipal(ctx context.Context, p *domain.Principal) context.Context {
	return context.WithValue(ctx, keyPrincipal, p)
}

// ClientIP returns the resolved client address.
func ClientIP(ctx context.Context) string {
	s, _ := ctx.Value(keyClientIP).(string)
	return s
}

// Logger returns a request-scoped logger.
func Logger(ctx context.Context, fallback *slog.Logger) *slog.Logger {
	if l, ok := ctx.Value(keyLogger).(*slog.Logger); ok {
		return l
	}
	return fallback
}

func newRequestID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func validRequestID(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Observe adds request ids, client IP resolution, access logging, metrics and
// panic recovery.
func Observe(log *slog.Logger, trusted []netip.Prefix, reqs *metrics.CounterVec, lat *metrics.HistogramVec, route func(*http.Request) string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			id := r.Header.Get(RequestIDHeader)
			if !validRequestID(id) {
				id = newRequestID()
			}
			ip := clientIP(r, trusted)
			l := log.With("request_id", id)
			ctx := context.WithValue(r.Context(), keyRequestID, id)
			ctx = context.WithValue(ctx, keyClientIP, ip)
			ctx = context.WithValue(ctx, keyLogger, l)
			w.Header().Set(RequestIDHeader, id)
			sw := &statusWriter{ResponseWriter: w}
			defer func() {
				if rec := recover(); rec != nil {
					if rec == http.ErrAbortHandler {
						panic(rec)
					}
					l.Error("panic serving request", "panic", fmt.Sprint(rec), "stack", string(debug.Stack()))
					if sw.status == 0 {
						http.Error(sw, "internal server error", http.StatusInternalServerError)
					}
				}
				rt := route(r)
				dur := time.Since(start)
				reqs.Inc(rt, strconv.Itoa(sw.status/100)+"xx")
				lat.Observe(dur.Seconds(), rt)
				level := slog.LevelInfo
				switch {
				case sw.status >= 500:
					level = slog.LevelError
				case rt == "static" || rt == "health":
					level = slog.LevelDebug
				}
				l.Log(r.Context(), level, "http request", "method", r.Method, "route", rt, "status", sw.status,
					"bytes", sw.bytes, "duration_ms", dur.Milliseconds(), "client_ip", ip)
			}()
			next.ServeHTTP(sw, r.WithContext(ctx))
		})
	}
}

// clientIP returns the peer address, or the right-most untrusted address in
// X-Forwarded-For when the peer is a trusted proxy.
func clientIP(r *http.Request, trusted []netip.Prefix) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || !isTrusted(peer, trusted) {
		return host
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
		if err != nil {
			break
		}
		if !isTrusted(a, trusted) {
			return a.String()
		}
	}
	return host
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	a = a.Unmap()
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// SecurityHeaders sets conservative browser security headers.
func SecurityHeaders(hsts bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; "+
				"connect-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "same-origin")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
			if hsts {
				h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RateLimit rejects requests over the limit for key(r).
func RateLimit(l *ratelimit.Limiter, key func(*http.Request) string, onLimit http.HandlerFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ok, wait := l.Allow(key(r)); !ok {
				w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
				onLimit(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ByClientIP keys rate limits by client address.
func ByClientIP(r *http.Request) string { return ClientIP(r.Context()) }

// SameOrigin reports whether a state-changing browser request came from our
// own origin (Origin, falling back to Referer). Requests with neither header
// are allowed here; the CSRF token check still applies.
func SameOrigin(r *http.Request, base *url.URL) bool {
	src := r.Header.Get("Origin")
	if src == "" || src == "null" {
		src = r.Header.Get("Referer")
		if src == "" {
			return r.Header.Get("Origin") != "null"
		}
	}
	u, err := url.Parse(src)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, base.Scheme) && strings.EqualFold(u.Host, base.Host)
}

// CSRFValid compares a submitted token with the session's in constant time.
func CSRFValid(p *domain.Principal, submitted string) bool {
	if p == nil || p.CSRFToken == "" || submitted == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(p.CSRFToken), []byte(submitted)) == 1
}

// IsSafeMethod reports whether m does not change state.
func IsSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// Problem is an RFC 9457 problem details body.
type Problem struct {
	Type      string            `json:"type,omitempty"`
	Title     string            `json:"title"`
	Status    int               `json:"status"`
	Detail    string            `json:"detail,omitempty"`
	Field     string            `json:"field,omitempty"`
	RequestID string            `json:"request_id,omitempty"`
	Extra     map[string]string `json:"extra,omitempty"`
}

// WriteJSON writes v as JSON.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}

// WriteProblem writes a problem+json error.
func WriteProblem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Problem{Title: http.StatusText(status), Status: status, Detail: detail, RequestID: RequestID(r.Context())})
}

// StatusFor maps service errors to HTTP statuses and safe messages. Unknown
// errors become 500 with a generic message (details are logged, not shown).
func StatusFor(err error) (int, string, string) {
	var ve *domain.ValidationError
	switch {
	case errors.As(err, &ve):
		return http.StatusUnprocessableEntity, ve.Error(), ve.Field
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound, "resource not found", ""
	case errors.Is(err, domain.ErrConflict):
		return http.StatusConflict, err.Error(), ""
	case errors.Is(err, domain.ErrUnauthorized):
		return http.StatusUnauthorized, "authentication required", ""
	case errors.Is(err, domain.ErrForbidden):
		return http.StatusForbidden, "your role does not allow this action", ""
	}
	return http.StatusInternalServerError, "internal error; see server logs for request id", ""
}

// WriteError maps err to a problem response and logs server errors.
func WriteError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	status, msg, field := StatusFor(err)
	if status >= 500 {
		Logger(r.Context(), log).Error("request failed", "error", err)
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Problem{Title: http.StatusText(status), Status: status, Detail: msg, Field: field, RequestID: RequestID(r.Context())})
}
