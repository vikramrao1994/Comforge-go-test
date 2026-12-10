package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/outbound"
	"github.com/vikramrao1994/hookrelay/internal/platform/redact"
	"github.com/vikramrao1994/hookrelay/internal/platform/secretbox"
	"github.com/vikramrao1994/hookrelay/internal/platform/signature"
)

// Ingestion errors, mapped to HTTP statuses by the transport.
var (
	ErrSourceDisabled = errors.New("source is disabled")
	ErrBadSignature   = errors.New("signature verification failed")
)

// IngestRequest is an inbound webhook.
type IngestRequest struct {
	Token      string
	Method     string
	Header     http.Header
	Body       []byte
	RemoteAddr string
}

// IngestOutcome is returned to the sender.
type IngestOutcome struct {
	*IngestResult
	SourceID int64
}

// Ingest authenticates and persists an inbound webhook and schedules its
// deliveries atomically. It does not wait for delivery.
func (s *Service) Ingest(ctx context.Context, r IngestRequest) (*IngestOutcome, error) {
	src, err := s.store.SourceByToken(ctx, r.Token)
	if err != nil {
		return nil, err
	}
	if !src.Enabled {
		return nil, ErrSourceDisabled
	}
	if err := s.verify(src, r.Header, r.Body); err != nil {
		return nil, err
	}
	key := strings.TrimSpace(r.Header.Get(src.IdempotencyHeader))
	if len(key) > 255 || !utf8.ValidString(key) || strings.ContainsRune(key, 0) {
		return nil, domain.Invalid(src.IdempotencyHeader, "must be valid UTF-8 and at most 255 bytes")
	}
	ct := r.Header.Get("Content-Type")
	if len(ct) > 255 {
		ct = ct[:255]
	}
	ev := &domain.Event{
		ID:             domain.NewID("evt", s.now()),
		SourceID:       src.ID,
		IdempotencyKey: key,
		Method:         r.Method,
		ContentType:    ct,
		Headers:        redact.Headers(r.Header, src.SignatureHeader),
		Body:           r.Body,
		RemoteAddr:     r.RemoteAddr,
	}
	res, err := s.store.InsertEvent(ctx, ev)
	if err != nil {
		return nil, err
	}
	return &IngestOutcome{IngestResult: res, SourceID: src.ID}, nil
}

// verify checks the signature against the current secret and, during a
// rotation grace period, the previous one.
func (s *Service) verify(src *domain.Source, h http.Header, body []byte) error {
	if src.SignatureMode == domain.SignatureNone {
		return nil
	}
	secrets := make([][]byte, 0, 2)
	cur, err := s.box.Open(src.SecretCiphertext, aadSourceSecret)
	if err != nil {
		return err
	}
	secrets = append(secrets, cur)
	if len(src.PreviousSecretCiphertext) > 0 && src.PreviousSecretExpiresAt != nil && s.now().Before(*src.PreviousSecretExpiresAt) {
		if prev, err := s.box.Open(src.PreviousSecretCiphertext, aadSourceSecret); err == nil {
			secrets = append(secrets, prev)
		}
	}
	header := h.Get(src.SignatureHeader)
	switch src.SignatureMode {
	case domain.SignatureHookRelay:
		err = signature.VerifyTimestamped(header, body, s.now(), s.opt.SigTolerance, secrets...)
	case domain.SignatureHMACSHA256:
		err = signature.VerifyHex(header, body, secrets...)
	default:
		err = signature.ErrMalformed
	}
	if err != nil {
		return errors.Join(ErrBadSignature, err)
	}
	return nil
}

// BuildRequest decrypts a destination's custom headers and signing secret
// into an outbound request template.
func BuildRequest(box *secretbox.Box, headerCT, secretCT []byte) (*outbound.Request, error) {
	req := &outbound.Request{}
	if len(headerCT) > 0 {
		b, err := box.Open(headerCT, aadDestinationHeader)
		if err != nil {
			return nil, err
		}
		var hs []domain.Header
		if err := json.Unmarshal(b, &hs); err != nil {
			return nil, err
		}
		for _, h := range hs {
			req.Headers = append(req.Headers, [2]string{h.Name, h.Value})
		}
	}
	secret, err := box.Open(secretCT, aadDestinationSecret)
	if err != nil {
		return nil, err
	}
	req.Secret = secret
	return req, nil
}
