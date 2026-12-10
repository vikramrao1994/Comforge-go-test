package service

import (
	"context"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
)

// IngestURL returns the public ingestion URL for a source.
func (s *Service) IngestURL(src *domain.Source) string {
	return s.opt.BaseURL + "/in/" + src.IngestToken
}

// SourceWithSecret is returned when a secret is created or rotated; the
// plaintext Secret is shown exactly once.
type SourceWithSecret struct {
	*domain.Source
	Secret string
}

// CreateSource creates a source with a fresh ingestion token and secret.
func (s *Service) CreateSource(ctx context.Context, actor *domain.Principal, in domain.SourceInput) (*SourceWithSecret, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	secret := newSigningSecret()
	ct, err := s.box.Seal([]byte(secret), aadSourceSecret)
	if err != nil {
		return nil, err
	}
	src := &domain.Source{
		Name: in.Name, Description: in.Description, IngestToken: randomToken(20),
		SignatureMode: in.SignatureMode, SignatureHeader: in.SignatureHeader, IdempotencyHeader: in.IdempotencyHeader,
		Enabled: in.Enabled, SecretCiphertext: ct, SecretHint: hint(secret), DestinationIDs: nonNilIDs(in.DestinationIDs),
	}
	if err := s.store.CreateSource(ctx, src); err != nil {
		return nil, err
	}
	return &SourceWithSecret{Source: src, Secret: secret}, nil
}

// UpdateSource saves editable fields.
func (s *Service) UpdateSource(ctx context.Context, actor *domain.Principal, id int64, in domain.SourceInput) (*domain.Source, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	src, err := s.store.SourceByID(ctx, id)
	if err != nil {
		return nil, err
	}
	src.Name, src.Description, src.Enabled = in.Name, in.Description, in.Enabled
	src.SignatureMode, src.SignatureHeader, src.IdempotencyHeader = in.SignatureMode, in.SignatureHeader, in.IdempotencyHeader
	src.DestinationIDs = in.DestinationIDs
	if err := s.store.UpdateSource(ctx, src); err != nil {
		return nil, err
	}
	return s.store.SourceByID(ctx, id)
}

// SetSourceEnabled enables or disables a source.
func (s *Service) SetSourceEnabled(ctx context.Context, actor *domain.Principal, id int64, enabled bool) error {
	if err := requireWrite(actor); err != nil {
		return err
	}
	return s.store.SetSourceEnabled(ctx, id, enabled)
}

// RotateSourceSecret issues a new secret. With keepPrevious, the old secret
// remains valid for the configured grace period so senders can switch over.
func (s *Service) RotateSourceSecret(ctx context.Context, actor *domain.Principal, id int64, keepPrevious bool) (*SourceWithSecret, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	secret := newSigningSecret()
	ct, err := s.box.Seal([]byte(secret), aadSourceSecret)
	if err != nil {
		return nil, err
	}
	var grace *time.Time
	if keepPrevious {
		t := s.now().Add(s.opt.RotationGrace)
		grace = &t
	}
	if err := s.store.RotateSourceSecret(ctx, id, ct, hint(secret), grace); err != nil {
		return nil, err
	}
	src, err := s.store.SourceByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return &SourceWithSecret{Source: src, Secret: secret}, nil
}

// DeleteSource deletes a source and its event history.
func (s *Service) DeleteSource(ctx context.Context, actor *domain.Principal, id int64) error {
	if err := requireWrite(actor); err != nil {
		return err
	}
	return s.store.DeleteSource(ctx, id)
}

// Source loads a source.
func (s *Service) Source(ctx context.Context, actor *domain.Principal, id int64) (*domain.Source, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	return s.store.SourceByID(ctx, id)
}

// ListSources lists sources with activity counters.
func (s *Service) ListSources(ctx context.Context, actor *domain.Principal, q string) ([]*SourceSummary, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	return s.store.ListSources(ctx, q)
}

func nonNilIDs(ids []int64) []int64 {
	if ids == nil {
		return []int64{}
	}
	return ids
}
