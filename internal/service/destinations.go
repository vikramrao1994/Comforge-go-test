package service

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/outbound"
	"github.com/vikramrao1994/hookrelay/internal/platform/ssrf"
)

// DestinationWithSecret carries the plaintext outbound signing secret, shown
// once at creation or rotation.
type DestinationWithSecret struct {
	*domain.Destination
	Secret string
}

func (s *Service) checkURL(ctx context.Context, raw string) error {
	if err := s.opt.SSRF.CheckURL(ctx, s.opt.Resolver, raw); err != nil {
		if errors.Is(err, ssrf.ErrBlocked) {
			return domain.Invalid("url", "points to a private, loopback or reserved address, which is blocked (see HOOKRELAY_SSRF_ALLOW_CIDRS for local development)")
		}
		return domain.Invalid("url", "%s", err.Error())
	}
	return nil
}

func (s *Service) sealHeaders(hs []domain.Header) ([]byte, []string, error) {
	if len(hs) == 0 {
		return nil, []string{}, nil
	}
	b, err := json.Marshal(hs)
	if err != nil {
		return nil, nil, err
	}
	ct, err := s.box.Seal(b, aadDestinationHeader)
	if err != nil {
		return nil, nil, err
	}
	names := make([]string, len(hs))
	for i, h := range hs {
		names[i] = h.Name
	}
	return ct, names, nil
}

func (s *Service) openHeaders(ct []byte) ([]domain.Header, error) {
	if len(ct) == 0 {
		return nil, nil
	}
	b, err := s.box.Open(ct, aadDestinationHeader)
	if err != nil {
		return nil, err
	}
	var hs []domain.Header
	return hs, json.Unmarshal(b, &hs)
}

// CreateDestination registers a destination.
func (s *Service) CreateDestination(ctx context.Context, actor *domain.Principal, in domain.DestinationInput) (*DestinationWithSecret, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	for _, h := range in.Headers {
		if h.Value == "" {
			return nil, domain.Invalid("headers", "value for %s is required", h.Name)
		}
	}
	if err := s.checkURL(ctx, in.URL); err != nil {
		return nil, err
	}
	hct, names, err := s.sealHeaders(in.Headers)
	if err != nil {
		return nil, err
	}
	secret := newSigningSecret()
	sct, err := s.box.Seal([]byte(secret), aadDestinationSecret)
	if err != nil {
		return nil, err
	}
	d := &domain.Destination{
		Name: in.Name, URL: in.URL, Description: in.Description, Enabled: in.Enabled, Timeout: in.Timeout,
		Retry: in.Retry, MaxInFlight: in.MaxInFlight, HeaderNames: names, HeaderCipher: hct,
		SecretCipher: sct, SecretHint: hint(secret), SourceIDs: nonNilIDs(in.SourceIDs),
	}
	if err := s.store.CreateDestination(ctx, d); err != nil {
		return nil, err
	}
	return &DestinationWithSecret{Destination: d, Secret: secret}, nil
}

// UpdateDestination saves editable fields. When in.Headers is non-nil it
// replaces the header set; headers submitted with an empty value keep their
// stored value.
func (s *Service) UpdateDestination(ctx context.Context, actor *domain.Principal, id int64, in domain.DestinationInput) (*domain.Destination, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	if err := in.Normalize(); err != nil {
		return nil, err
	}
	d, err := s.store.DestinationByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.URL != d.URL {
		if err := s.checkURL(ctx, in.URL); err != nil {
			return nil, err
		}
	}
	if in.Headers != nil {
		old, err := s.openHeaders(d.HeaderCipher)
		if err != nil {
			return nil, err
		}
		prev := map[string]string{}
		for _, h := range old {
			prev[h.Name] = h.Value
		}
		for i := range in.Headers {
			if in.Headers[i].Value == "" {
				v, ok := prev[in.Headers[i].Name]
				if !ok {
					return nil, domain.Invalid("headers", "value for %s is required", in.Headers[i].Name)
				}
				in.Headers[i].Value = v
			}
		}
		if d.HeaderCipher, d.HeaderNames, err = s.sealHeaders(in.Headers); err != nil {
			return nil, err
		}
		d.HeadersUpdated = true
	}
	d.Name, d.URL, d.Description, d.Enabled = in.Name, in.URL, in.Description, in.Enabled
	d.Timeout, d.Retry, d.MaxInFlight, d.SourceIDs = in.Timeout, in.Retry, in.MaxInFlight, in.SourceIDs
	if err := s.store.UpdateDestination(ctx, d); err != nil {
		return nil, err
	}
	return s.store.DestinationByID(ctx, id)
}

// SetDestinationEnabled enables or disables a destination.
func (s *Service) SetDestinationEnabled(ctx context.Context, actor *domain.Principal, id int64, enabled bool) error {
	if err := requireWrite(actor); err != nil {
		return err
	}
	return s.store.SetDestinationEnabled(ctx, id, enabled)
}

// RotateDestinationSecret issues a new outbound signing secret.
func (s *Service) RotateDestinationSecret(ctx context.Context, actor *domain.Principal, id int64) (*DestinationWithSecret, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	secret := newSigningSecret()
	ct, err := s.box.Seal([]byte(secret), aadDestinationSecret)
	if err != nil {
		return nil, err
	}
	if err := s.store.RotateDestinationSecret(ctx, id, ct, hint(secret)); err != nil {
		return nil, err
	}
	d, err := s.store.DestinationByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return &DestinationWithSecret{Destination: d, Secret: secret}, nil
}

// DeleteDestination deletes a destination and its deliveries.
func (s *Service) DeleteDestination(ctx context.Context, actor *domain.Principal, id int64) error {
	if err := requireWrite(actor); err != nil {
		return err
	}
	return s.store.DeleteDestination(ctx, id)
}

// Destination loads a destination with statistics for the last 7 days.
func (s *Service) Destination(ctx context.Context, actor *domain.Principal, id int64) (*DestinationSummary, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	return s.store.DestinationSummaryByID(ctx, id, s.now().Add(-7*24*time.Hour))
}

// ListDestinations lists destinations with 7-day statistics.
func (s *Service) ListDestinations(ctx context.Context, actor *domain.Principal, q string) ([]*DestinationSummary, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	return s.store.ListDestinations(ctx, q, s.now().Add(-7*24*time.Hour))
}

// TestResult is the outcome of a connectivity test.
type TestResult struct {
	OK         bool
	StatusCode int
	DurationMS int64
	Error      string
	Body       string
}

// TestDestination sends a signed "hookrelay.test" request through the same
// SSRF-protected client used for deliveries. Nothing is persisted.
func (s *Service) TestDestination(ctx context.Context, actor *domain.Principal, id int64) (*TestResult, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	d, err := s.store.DestinationByID(ctx, id)
	if err != nil {
		return nil, err
	}
	req, err := s.buildRequest(d.HeaderCipher, d.SecretCipher)
	if err != nil {
		return nil, err
	}
	now := s.now()
	body, _ := json.Marshal(map[string]any{
		"type": "hookrelay.test", "destination_id": d.ID, "sent_at": now.UTC().Format(time.RFC3339),
		"message": "Connectivity test from HookRelay. No action is required.",
	})
	req.URL, req.Body, req.ContentType, req.Timeout, req.Now = d.URL, body, "application/json", d.Timeout, now
	req.EventID, req.DeliveryID, req.Attempt = "evt_test", "dlv_test", 1
	resp := s.sender.Send(ctx, req)
	out := &TestResult{StatusCode: resp.StatusCode, DurationMS: resp.Duration.Milliseconds(), Error: resp.ErrText, Body: resp.Body}
	out.OK = resp.Err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300
	return out, nil
}

// buildRequest decrypts destination headers and secret into a request.
func (s *Service) buildRequest(headerCT, secretCT []byte) (*outbound.Request, error) {
	return BuildRequest(s.box, headerCT, secretCT)
}
