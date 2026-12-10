// Package domain holds HookRelay's core types and the pure rules that govern
// them (delivery state, retry policy, validation). It performs no I/O.
package domain

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Common errors surfaced to transports.
var (
	ErrNotFound      = errors.New("not found")
	ErrConflict      = errors.New("conflict")
	ErrUnauthorized  = errors.New("unauthorized")
	ErrForbidden     = errors.New("forbidden")
	ErrInvalidSecret = errors.New("invalid signature")
)

// ValidationError describes invalid user input. Field is optional.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

// Invalid builds a ValidationError.
func Invalid(field, format string, args ...any) error {
	return &ValidationError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// Role is an administrative user's role.
type Role string

const (
	RoleAdmin  Role = "admin"
	RoleViewer Role = "viewer"
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return r == RoleAdmin || r == RoleViewer }

// CanWrite reports whether the role may mutate state.
func (r Role) CanWrite() bool { return r == RoleAdmin }

// User is an administrative user.
type User struct {
	ID           int64
	Email        string
	Name         string
	Role         Role
	PasswordHash string
	CreatedAt    time.Time
	LastLoginAt  *time.Time
}

// Principal is the authenticated actor for a request.
type Principal struct {
	UserID    int64
	Email     string
	Role      Role
	SessionID int64 // zero for API tokens
	TokenID   int64 // zero for sessions
	CSRFToken string
}

// CanWrite reports whether the principal may mutate state.
func (p *Principal) CanWrite() bool { return p != nil && p.Role.CanWrite() }

// SignatureMode selects how a source authenticates inbound webhooks.
type SignatureMode string

const (
	// SignatureHookRelay is "t=<unix>,v1=<hex hmac-sha256(t + '.' + body)>"
	// with timestamp tolerance (replay protection).
	SignatureHookRelay SignatureMode = "hookrelay"
	// SignatureHMACSHA256 is a hex HMAC-SHA256 of the body in a configurable
	// header, optionally prefixed with "sha256=" (GitHub-style).
	SignatureHMACSHA256 SignatureMode = "hmac_sha256"
	// SignatureNone disables verification. Must be chosen explicitly.
	SignatureNone SignatureMode = "none"
)

// Valid reports whether m is known.
func (m SignatureMode) Valid() bool {
	switch m {
	case SignatureHookRelay, SignatureHMACSHA256, SignatureNone:
		return true
	}
	return false
}

// DefaultSignatureHeader is used when a source does not name one.
const DefaultSignatureHeader = "X-HookRelay-Signature"

// DefaultIdempotencyHeader is used when a source does not name one.
const DefaultIdempotencyHeader = "Idempotency-Key"

// Source is a webhook ingestion endpoint.
type Source struct {
	ID                int64
	Name              string
	Slug              string
	Description       string
	IngestToken       string // public path component of the ingestion URL
	SignatureMode     SignatureMode
	SignatureHeader   string
	IdempotencyHeader string
	Enabled           bool
	SecretHint        string // last 4 characters of the current secret
	SecretRotatedAt   time.Time
	// Ciphertexts; never rendered.
	SecretCiphertext         []byte
	PreviousSecretCiphertext []byte
	PreviousSecretExpiresAt  *time.Time
	CreatedAt                time.Time
	UpdatedAt                time.Time
	DestinationIDs           []int64
}

// SourceInput is the editable subset of a Source.
type SourceInput struct {
	Name              string
	Description       string
	SignatureMode     SignatureMode
	SignatureHeader   string
	IdempotencyHeader string
	Enabled           bool
	DestinationIDs    []int64
}

// Normalize trims and defaults fields, then validates them.
func (in *SourceInput) Normalize() error {
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	in.SignatureHeader = strings.TrimSpace(in.SignatureHeader)
	in.IdempotencyHeader = strings.TrimSpace(in.IdempotencyHeader)
	if in.SignatureMode == "" {
		in.SignatureMode = SignatureHookRelay
	}
	if in.SignatureHeader == "" {
		in.SignatureHeader = DefaultSignatureHeader
	}
	if in.IdempotencyHeader == "" {
		in.IdempotencyHeader = DefaultIdempotencyHeader
	}
	switch {
	case in.Name == "":
		return Invalid("name", "is required")
	case len(in.Name) > 100:
		return Invalid("name", "must be at most 100 characters")
	case len(in.Description) > 500:
		return Invalid("description", "must be at most 500 characters")
	case !in.SignatureMode.Valid():
		return Invalid("signature_mode", "must be one of hookrelay, hmac_sha256, none")
	case !validHeaderName(in.SignatureHeader):
		return Invalid("signature_header", "is not a valid header name")
	case !validHeaderName(in.IdempotencyHeader):
		return Invalid("idempotency_header", "is not a valid header name")
	}
	return nil
}

// RetryPolicy controls automatic retries for a destination.
type RetryPolicy struct {
	MaxAttempts    int           // total attempts including the first
	InitialBackoff time.Duration // delay before the second attempt (before jitter)
	MaxBackoff     time.Duration // cap on a single delay
}

// DefaultRetryPolicy is applied to new destinations.
var DefaultRetryPolicy = RetryPolicy{MaxAttempts: 8, InitialBackoff: 10 * time.Second, MaxBackoff: time.Hour}

// Validate checks the policy bounds.
func (p RetryPolicy) Validate() error {
	switch {
	case p.MaxAttempts < 1 || p.MaxAttempts > 50:
		return Invalid("max_attempts", "must be between 1 and 50")
	case p.InitialBackoff < time.Second || p.InitialBackoff > time.Hour:
		return Invalid("initial_backoff_seconds", "must be between 1 and 3600")
	case p.MaxBackoff < p.InitialBackoff || p.MaxBackoff > 24*time.Hour:
		return Invalid("max_backoff_seconds", "must be between the initial backoff and 86400")
	}
	return nil
}

// Header is one custom outbound request header.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Destination is an HTTP endpoint events are forwarded to.
type Destination struct {
	ID             int64
	Name           string
	URL            string
	Description    string
	Enabled        bool
	Timeout        time.Duration
	Retry          RetryPolicy
	MaxInFlight    int
	HeaderNames    []string // names only; values stay encrypted
	SecretHint     string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	SourceIDs      []int64
	HeaderCipher   []byte // encrypted JSON []Header
	SecretCipher   []byte // encrypted outbound signing secret
	HeadersUpdated bool   // set by service when HeaderCipher should be written
}

// DestinationInput is the editable subset of a Destination.
type DestinationInput struct {
	Name        string
	URL         string
	Description string
	Enabled     bool
	Timeout     time.Duration
	Retry       RetryPolicy
	MaxInFlight int
	// Headers replaces all custom headers when non-nil. A header whose Value
	// is empty keeps its previously stored value (lets forms omit secrets).
	Headers   []Header
	SourceIDs []int64
}

// Forbidden outbound headers: hop-by-hop or ones HookRelay controls.
var reservedHeaders = map[string]bool{
	"Host": true, "Content-Length": true, "Transfer-Encoding": true, "Connection": true,
	"Upgrade": true, "Te": true, "Trailer": true, "Proxy-Authorization": true,
	"Keep-Alive": true, "Expect": true,
}

// Normalize trims and validates destination input. URL safety (SSRF) is
// checked separately because it needs network policy.
func (in *DestinationInput) Normalize() error {
	in.Name = strings.TrimSpace(in.Name)
	in.URL = strings.TrimSpace(in.URL)
	in.Description = strings.TrimSpace(in.Description)
	if in.Timeout == 0 {
		in.Timeout = 10 * time.Second
	}
	if in.Retry == (RetryPolicy{}) {
		in.Retry = DefaultRetryPolicy
	}
	if in.MaxInFlight == 0 {
		in.MaxInFlight = 4
	}
	switch {
	case in.Name == "":
		return Invalid("name", "is required")
	case len(in.Name) > 100:
		return Invalid("name", "must be at most 100 characters")
	case len(in.Description) > 500:
		return Invalid("description", "must be at most 500 characters")
	case in.Timeout < time.Second || in.Timeout > 60*time.Second:
		return Invalid("timeout_seconds", "must be between 1 and 60")
	case in.MaxInFlight < 1 || in.MaxInFlight > 64:
		return Invalid("max_in_flight", "must be between 1 and 64")
	}
	if err := ValidateDestinationURL(in.URL); err != nil {
		return err
	}
	if err := in.Retry.Validate(); err != nil {
		return err
	}
	if len(in.Headers) > 20 {
		return Invalid("headers", "at most 20 custom headers are allowed")
	}
	seen := map[string]bool{}
	for i := range in.Headers {
		h := &in.Headers[i]
		h.Name = strings.TrimSpace(h.Name)
		if !validHeaderName(h.Name) {
			return Invalid("headers", "%q is not a valid header name", h.Name)
		}
		h.Name = http.CanonicalHeaderKey(h.Name)
		if reservedHeaders[h.Name] || strings.HasPrefix(h.Name, "X-Hookrelay-") {
			return Invalid("headers", "%s is reserved", h.Name)
		}
		if strings.ContainsAny(h.Value, "\r\n") || len(h.Value) > 4096 {
			return Invalid("headers", "value for %s is invalid", h.Name)
		}
		if seen[h.Name] {
			return Invalid("headers", "%s is duplicated", h.Name)
		}
		seen[h.Name] = true
	}
	return nil
}

// ValidateDestinationURL checks URL syntax (not network reachability).
func ValidateDestinationURL(raw string) error {
	if raw == "" {
		return Invalid("url", "is required")
	}
	if len(raw) > 2048 {
		return Invalid("url", "must be at most 2048 characters")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return Invalid("url", "must be an absolute http(s) URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return Invalid("url", "scheme must be http or https")
	}
	if u.User != nil {
		return Invalid("url", "must not contain credentials; use a custom header")
	}
	if u.Fragment != "" {
		return Invalid("url", "must not contain a fragment")
	}
	return nil
}

func validHeaderName(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for _, c := range s {
		// RFC 7230 token characters.
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)) {
			return false
		}
	}
	return true
}

// Event is a received webhook.
type Event struct {
	ID             string // "evt_" + ULID-like identifier
	SourceID       int64
	SourceName     string
	IdempotencyKey string
	Method         string
	ContentType    string
	Headers        map[string]string // redacted
	Body           []byte
	BodySize       int
	RemoteAddr     string
	ReceivedAt     time.Time
	DeliveryCount  int
	FailedCount    int
}

// DeliveryStatus is the state of a delivery.
type DeliveryStatus string

const (
	StatusPending    DeliveryStatus = "pending"    // not yet attempted
	StatusProcessing DeliveryStatus = "processing" // leased by a worker
	StatusRetrying   DeliveryStatus = "retrying"   // attempted, retry scheduled
	StatusSucceeded  DeliveryStatus = "succeeded"
	StatusFailed     DeliveryStatus = "failed" // terminal: attempts exhausted or non-retryable
)

// AllStatuses lists statuses in display order.
var AllStatuses = []DeliveryStatus{StatusPending, StatusProcessing, StatusRetrying, StatusSucceeded, StatusFailed}

// Valid reports whether s is known.
func (s DeliveryStatus) Valid() bool {
	for _, v := range AllStatuses {
		if v == s {
			return true
		}
	}
	return false
}

// Terminal reports whether no further automatic attempts will occur.
func (s DeliveryStatus) Terminal() bool { return s == StatusSucceeded || s == StatusFailed }

// Delivery is one event routed to one destination.
type Delivery struct {
	ID              string // "dlv_..."
	EventID         string
	DestinationID   int64
	DestinationName string
	SourceID        int64
	SourceName      string
	Status          DeliveryStatus
	AttemptCount    int
	MaxAttempts     int
	NextAttemptAt   *time.Time
	LastStatusCode  *int
	LastError       string
	LastDurationMS  *int
	ReplayOf        string // original delivery id when this is a replay
	ReplayID        *int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
	CompletedAt     *time.Time
}

// IsReplay reports whether the delivery was created by a replay.
func (d *Delivery) IsReplay() bool { return d.ReplayID != nil }

// Attempt is one HTTP request made for a delivery.
type Attempt struct {
	ID             int64
	DeliveryID     string
	Number         int
	StartedAt      time.Time
	DurationMS     int
	StatusCode     *int
	Error          string
	ResponseBody   string // truncated, sanitized
	ResponseHeader map[string]string
	Retryable      bool
}

// Replay records a manual replay request.
type Replay struct {
	ID               int64
	EventID          string
	DestinationID    int64
	OriginalDelivery string
	NewDelivery      string
	RequestedBy      int64
	RequestedByEmail string
	Reason           string
	CreatedAt        time.Time
}

// APIToken is a bearer token for the REST API.
type APIToken struct {
	ID         int64
	UserID     int64
	Name       string
	Prefix     string
	Scope      Role // admin = read/write, viewer = read-only
	CreatedAt  time.Time
	LastUsedAt *time.Time
	ExpiresAt  *time.Time
}
