// Package service implements HookRelay's use cases on top of the store:
// authentication, source and destination management, ingestion and replay.
// Every mutating method takes the acting principal and enforces
// authorization, so transports cannot forget to.
package service

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"log/slog"
	"strings"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/outbound"
	"github.com/vikramrao1994/hookrelay/internal/platform/password"
	"github.com/vikramrao1994/hookrelay/internal/platform/secretbox"
	"github.com/vikramrao1994/hookrelay/internal/platform/ssrf"
	"github.com/vikramrao1994/hookrelay/internal/store"
)

// Re-exported store types so transports depend on this package only.
type (
	EventFilter        = store.EventFilter
	DeliveryFilter     = store.DeliveryFilter
	Page               = store.Page
	IngestResult       = store.IngestResult
	SourceSummary      = store.SourceSummary
	DestinationSummary = store.DestinationSummary
	DestinationStats   = store.DestinationStats
	Overview           = store.Overview
	ActivityBucket     = store.ActivityBucket
)

// Options configure a Service.
type Options struct {
	BaseURL        string // public base URL used to build ingestion URLs
	SigTolerance   time.Duration
	SessionTTL     time.Duration
	SessionIdle    time.Duration
	PasswordParams password.Params
	SSRF           ssrf.Policy
	Resolver       ssrf.Resolver // nil = system resolver
	RotationGrace  time.Duration // how long a rotated source secret stays valid
	MaxBodyBytes   int64
}

// Service is the application core.
type Service struct {
	store  *store.Store
	box    *secretbox.Box
	sender *outbound.Sender
	opt    Options
	log    *slog.Logger
	now    func() time.Time
}

// New builds a Service.
func New(st *store.Store, box *secretbox.Box, sender *outbound.Sender, opt Options, log *slog.Logger) *Service {
	if opt.SigTolerance == 0 {
		opt.SigTolerance = 5 * time.Minute
	}
	if opt.SessionTTL == 0 {
		opt.SessionTTL = 24 * time.Hour
	}
	if opt.SessionIdle == 0 {
		opt.SessionIdle = 2 * time.Hour
	}
	if opt.PasswordParams == (password.Params{}) {
		opt.PasswordParams = password.Default
	}
	if opt.RotationGrace == 0 {
		opt.RotationGrace = 24 * time.Hour
	}
	opt.BaseURL = strings.TrimRight(opt.BaseURL, "/")
	return &Service{store: st, box: box, sender: sender, opt: opt, log: log, now: time.Now}
}

// SetClock overrides the clock (tests).
func (s *Service) SetClock(now func() time.Time) { s.now = now }

// Options returns the configured options.
func (s *Service) Options() Options { return s.opt }

// Ping checks the database.
func (s *Service) Ping(ctx context.Context) error { return s.store.Ping(ctx) }

func requireWrite(p *domain.Principal) error {
	if p == nil {
		return domain.ErrUnauthorized
	}
	if !p.CanWrite() {
		return domain.ErrForbidden
	}
	return nil
}

func requireRead(p *domain.Principal) error {
	if p == nil {
		return domain.ErrUnauthorized
	}
	return nil
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return strings.ToLower(b32.EncodeToString(b))
}

// newSigningSecret returns a "whsec_" secret with 256 bits of entropy.
func newSigningSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "whsec_" + base64.RawURLEncoding.EncodeToString(b)
}

func hint(secret string) string {
	if len(secret) < 4 {
		return ""
	}
	return secret[len(secret)-4:]
}

// Ciphertext purposes, bound as AEAD additional data.
var (
	aadSourceSecret      = []byte("hookrelay:source-secret")
	aadDestinationSecret = []byte("hookrelay:destination-secret")
	aadDestinationHeader = []byte("hookrelay:destination-headers")
)
