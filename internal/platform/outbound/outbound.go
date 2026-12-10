// Package outbound sends signed webhook requests to destinations and
// captures a bounded, sanitized view of the response.
package outbound

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/platform/redact"
	"github.com/vikramrao1994/hookrelay/internal/platform/signature"
	"github.com/vikramrao1994/hookrelay/internal/platform/ssrf"
)

// Header names HookRelay sets on every outbound request.
const (
	HeaderEventID    = "X-HookRelay-Event-Id"
	HeaderDeliveryID = "X-HookRelay-Delivery-Id"
	HeaderAttempt    = "X-HookRelay-Attempt"
	HeaderTimestamp  = "X-HookRelay-Timestamp"
	HeaderSignature  = "X-HookRelay-Signature"
	HeaderReplay     = "X-HookRelay-Replay"
)

// Request is one outbound delivery attempt.
type Request struct {
	URL         string
	Headers     [][2]string // custom headers (name, value)
	ContentType string
	Body        []byte
	Secret      []byte // signs "t.body" into X-HookRelay-Signature
	EventID     string
	DeliveryID  string
	Attempt     int
	Replay      bool
	Timeout     time.Duration
	Now         time.Time
}

// Response is the captured result of an attempt.
type Response struct {
	StatusCode int
	Headers    map[string]string
	Body       string // first StoreBytes bytes, sanitized
	Duration   time.Duration
	RetryAfter time.Duration
	Err        error  // transport error (nil when a response was received)
	ErrText    string // sanitized error description for storage/display
}

// Sender performs requests through an SSRF-safe client.
type Sender struct {
	Client     *http.Client
	MaxRead    int64 // response bytes read before discarding (protects memory)
	StoreBytes int   // response bytes kept for display
	UserAgent  string
}

// NewSender builds a Sender enforcing policy.
func NewSender(policy ssrf.Policy, maxRead int64) *Sender {
	return &Sender{Client: policy.NewClient(60 * time.Second), MaxRead: maxRead, StoreBytes: 4096, UserAgent: "HookRelay/1.0"}
}

// Send performs the request. It never returns an error: failures are
// described in the Response so they can be recorded as attempts.
func (s *Sender) Send(ctx context.Context, r *Request) *Response {
	if r.Now.IsZero() {
		r.Now = time.Now()
	}
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL, bytes.NewReader(r.Body))
	if err != nil {
		return &Response{Err: err, ErrText: "invalid request: " + redact.Error(err.Error())}
	}
	for _, h := range r.Headers {
		req.Header.Set(h[0], h[1])
	}
	ct := r.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("User-Agent", s.UserAgent)
	req.Header.Set(HeaderEventID, r.EventID)
	req.Header.Set(HeaderDeliveryID, r.DeliveryID)
	req.Header.Set(HeaderAttempt, strconv.Itoa(r.Attempt))
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(r.Now.Unix(), 10))
	if r.Replay {
		req.Header.Set(HeaderReplay, "true")
	}
	if len(r.Secret) > 0 {
		req.Header.Set(HeaderSignature, signature.Sign(r.Secret, r.Body, r.Now))
	}

	start := time.Now()
	resp, err := s.Client.Do(req)
	out := &Response{}
	if err != nil {
		out.Duration = time.Since(start)
		out.Err = err
		out.ErrText = Describe(err, r.Timeout)
		return out
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, s.MaxRead))
	// Drain a little more so the connection can be reused, but never unbounded.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	out.Duration = time.Since(start)
	out.StatusCode = resp.StatusCode
	out.Headers = redact.Headers(resp.Header)
	out.Body = redact.Text(body, s.StoreBytes)
	out.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		out.ErrText = "response body read failed: " + Describe(readErr, r.Timeout)
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		out.ErrText = "redirect not followed (HTTP " + strconv.Itoa(resp.StatusCode) + "); update the destination URL"
	}
	return out
}

// Describe turns a transport error into an actionable, sanitized message.
func Describe(err error, timeout time.Duration) string {
	var dnsErr *net.DNSError
	var opErr *net.OpError
	switch {
	case errors.Is(err, ssrf.ErrBlocked):
		return "blocked by SSRF protection: destination resolves to a private, loopback or reserved address"
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return "timed out after " + timeout.String()
	case errors.Is(err, context.Canceled):
		return "request cancelled (shutdown)"
	case errors.As(err, &dnsErr):
		return "DNS lookup failed for " + dnsErr.Name
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "connection failed: " + redact.Error(opErr.Err.Error())
	}
	return redact.Error(err.Error())
}

func isTimeout(err error) bool {
	var te interface{ Timeout() bool }
	return errors.As(err, &te) && te.Timeout()
}

func parseRetryAfter(v string, now time.Time) time.Duration {
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}
