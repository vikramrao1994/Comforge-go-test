package service_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/config"
	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/secretbox"
	"github.com/vikramrao1994/hookrelay/internal/platform/signature"
	"github.com/vikramrao1994/hookrelay/internal/service"
	"github.com/vikramrao1994/hookrelay/internal/testutil"
)

var (
	ctx    = context.Background()
	admin  = &domain.Principal{UserID: 0, Role: domain.RoleAdmin}
	viewer = &domain.Principal{UserID: 0, Role: domain.RoleViewer}
)

func newService(t *testing.T) *service.Service {
	return testutil.App(t, nil).Service
}

func ingest(svc *service.Service, token string, body []byte, hdr map[string]string) (*service.IngestOutcome, error) {
	h := http.Header{}
	for k, v := range hdr {
		h.Set(k, v)
	}
	return svc.Ingest(ctx, service.IngestRequest{Token: token, Method: "POST", Header: h, Body: body})
}

func TestIngestSignatureModes(t *testing.T) {
	svc := newService(t)
	body := []byte(`{"ok":true}`)

	hr, err := svc.CreateSource(ctx, admin, domain.SourceInput{Name: "hr", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	good := signature.Sign([]byte(hr.Secret), body, time.Now())
	if _, err := ingest(svc, hr.IngestToken, body, map[string]string{"X-HookRelay-Signature": good}); err != nil {
		t.Errorf("valid hookrelay signature rejected: %v", err)
	}
	for name, hdr := range map[string]map[string]string{
		"missing":   {},
		"wrong key": {"X-HookRelay-Signature": signature.Sign([]byte("nope"), body, time.Now())},
		"stale":     {"X-HookRelay-Signature": signature.Sign([]byte(hr.Secret), body, time.Now().Add(-time.Hour))},
	} {
		if _, err := ingest(svc, hr.IngestToken, body, hdr); !errors.Is(err, service.ErrBadSignature) {
			t.Errorf("%s: expected ErrBadSignature, got %v", name, err)
		}
	}

	gh, _ := svc.CreateSource(ctx, admin, domain.SourceInput{Name: "gh", Enabled: true, SignatureMode: domain.SignatureHMACSHA256, SignatureHeader: "X-Hub-Signature-256"})
	if _, err := ingest(svc, gh.IngestToken, body, map[string]string{"X-Hub-Signature-256": "sha256=" + signature.HexMAC([]byte(gh.Secret), body)}); err != nil {
		t.Errorf("valid GitHub-style signature rejected: %v", err)
	}

	open, _ := svc.CreateSource(ctx, admin, domain.SourceInput{Name: "open", Enabled: true, SignatureMode: domain.SignatureNone})
	if _, err := ingest(svc, open.IngestToken, body, nil); err != nil {
		t.Errorf("unsigned source rejected request: %v", err)
	}

	if _, err := ingest(svc, "unknown-token-xxxxxxxx", body, nil); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown token: %v", err)
	}
	_ = svc.SetSourceEnabled(ctx, admin, open.ID, false)
	if _, err := ingest(svc, open.IngestToken, body, nil); !errors.Is(err, service.ErrSourceDisabled) {
		t.Errorf("disabled source: %v", err)
	}
}

func TestIngestRedactsStoredHeaders(t *testing.T) {
	svc := newService(t)
	src, _ := svc.CreateSource(ctx, admin, domain.SourceInput{Name: "s", Enabled: true, SignatureMode: domain.SignatureNone})
	out, err := ingest(svc, src.IngestToken, []byte("x"), map[string]string{"Authorization": "Bearer top-secret", "X-Trace": "abc"})
	if err != nil {
		t.Fatal(err)
	}
	ev, _ := svc.Event(ctx, admin, out.EventID)
	if ev.Headers["Authorization"] != "[REDACTED]" || ev.Headers["X-Trace"] != "abc" {
		t.Fatalf("headers stored as %v", ev.Headers)
	}
}

func TestIngestRejectsOversizedIdempotencyKey(t *testing.T) {
	svc := newService(t)
	src, _ := svc.CreateSource(ctx, admin, domain.SourceInput{Name: "s", Enabled: true, SignatureMode: domain.SignatureNone})
	var ve *domain.ValidationError
	if _, err := ingest(svc, src.IngestToken, []byte("x"), map[string]string{"Idempotency-Key": string(bytes.Repeat([]byte("k"), 300))}); !errors.As(err, &ve) {
		t.Fatalf("expected validation error, got %v", err)
	}
}

func TestSecretRotationGracePeriod(t *testing.T) {
	svc := newService(t)
	body := []byte("{}")
	src, _ := svc.CreateSource(ctx, admin, domain.SourceInput{Name: "s", Enabled: true})
	oldSecret := []byte(src.Secret)

	rotated, err := svc.RotateSourceSecret(ctx, admin, src.ID, true)
	if err != nil || rotated.Secret == src.Secret {
		t.Fatalf("rotate: %v", err)
	}
	sig := func(s []byte) map[string]string {
		return map[string]string{"X-HookRelay-Signature": signature.Sign(s, body, time.Now())}
	}
	if _, err := ingest(svc, src.IngestToken, body, sig(oldSecret)); err != nil {
		t.Errorf("old secret rejected during grace period: %v", err)
	}
	if _, err := ingest(svc, src.IngestToken, body, sig([]byte(rotated.Secret))); err != nil {
		t.Errorf("new secret rejected: %v", err)
	}
	svc.SetClock(func() time.Time { return time.Now().Add(25 * time.Hour) })
	if _, err := ingest(svc, src.IngestToken, body, map[string]string{"X-HookRelay-Signature": signature.Sign(oldSecret, body, time.Now().Add(25*time.Hour))}); !errors.Is(err, service.ErrBadSignature) {
		t.Errorf("old secret accepted after grace period: %v", err)
	}
	svc.SetClock(time.Now)

	// Immediate rotation invalidates the old secret at once.
	again, _ := svc.RotateSourceSecret(ctx, admin, src.ID, false)
	if _, err := ingest(svc, src.IngestToken, body, sig([]byte(rotated.Secret))); !errors.Is(err, service.ErrBadSignature) {
		t.Errorf("previous secret accepted after immediate rotation: %v", err)
	}
	if _, err := ingest(svc, src.IngestToken, body, sig([]byte(again.Secret))); err != nil {
		t.Errorf("latest secret rejected: %v", err)
	}
}

func TestAuthorizationIsEnforcedByServices(t *testing.T) {
	svc := newService(t)
	src, _ := svc.CreateSource(ctx, admin, domain.SourceInput{Name: "s", Enabled: true})
	writes := map[string]func(p *domain.Principal) error{
		"create source": func(p *domain.Principal) error {
			_, err := svc.CreateSource(ctx, p, domain.SourceInput{Name: "x"})
			return err
		},
		"delete source": func(p *domain.Principal) error { return svc.DeleteSource(ctx, p, src.ID) },
		"rotate secret": func(p *domain.Principal) error { _, err := svc.RotateSourceSecret(ctx, p, src.ID, false); return err },
		"toggle source": func(p *domain.Principal) error { return svc.SetSourceEnabled(ctx, p, src.ID, false) },
		"create dest": func(p *domain.Principal) error {
			_, err := svc.CreateDestination(ctx, p, domain.DestinationInput{Name: "d", URL: "http://127.0.0.1:1"})
			return err
		},
		"replay":     func(p *domain.Principal) error { _, err := svc.ReplayDelivery(ctx, p, "dlv_x", ""); return err },
		"list users": func(p *domain.Principal) error { _, err := svc.ListUsers(ctx, p); return err },
		"admin token": func(p *domain.Principal) error {
			_, err := svc.CreateAPIToken(ctx, p, "t", domain.RoleAdmin, 0)
			return err
		},
	}
	for name, fn := range writes {
		if err := fn(viewer); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("viewer %s: got %v, want ErrForbidden", name, err)
		}
		if err := fn(nil); !errors.Is(err, domain.ErrUnauthorized) {
			t.Errorf("anonymous %s: got %v, want ErrUnauthorized", name, err)
		}
	}
	if _, err := svc.ListSources(ctx, viewer, ""); err != nil {
		t.Errorf("viewer cannot read: %v", err)
	}
}

func TestLoginAndSessions(t *testing.T) {
	svc := newService(t)
	if _, err := svc.BootstrapAdmin(ctx, "root@example.com", "a very long password"); err != nil {
		t.Fatal(err)
	}
	if created, _ := svc.BootstrapAdmin(ctx, "other@example.com", "a very long password"); created {
		t.Fatal("bootstrap must only run when no users exist")
	}
	if _, _, err := svc.Login(ctx, "root@example.com", "wrong password!", "", ""); !errors.Is(err, service.ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, _, err := svc.Login(ctx, "nobody@example.com", "a very long password", "", ""); !errors.Is(err, service.ErrInvalidCredentials) {
		t.Fatalf("unknown user must give the same error: %v", err)
	}
	token, p, err := svc.Login(ctx, "ROOT@example.com", "a very long password", "127.0.0.1", "test")
	if err != nil || p.Role != domain.RoleAdmin || p.CSRFToken == "" {
		t.Fatalf("login: %+v %v", p, err)
	}
	got, err := svc.AuthenticateSession(ctx, token)
	if err != nil || got.UserID != p.UserID || got.CSRFToken != p.CSRFToken {
		t.Fatalf("session lookup: %+v %v", got, err)
	}
	if err := svc.ChangePassword(ctx, got, "a very long password", "an even longer password"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AuthenticateSession(ctx, token); err != nil {
		t.Fatal("the session that changed the password must stay valid")
	}
	if err := svc.Logout(ctx, token); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AuthenticateSession(ctx, token); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("session valid after logout: %v", err)
	}

	// API tokens: scope caps the owner's role; tokens cannot mint tokens.
	_, p, _ = svc.Login(ctx, "root@example.com", "an even longer password", "", "")
	ro, err := svc.CreateAPIToken(ctx, p, "ro", domain.RoleViewer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	tp, err := svc.AuthenticateAPIToken(ctx, ro.Token)
	if err != nil || tp.Role != domain.RoleViewer {
		t.Fatalf("read-only token resolved to %+v %v", tp, err)
	}
	if _, err := svc.CreateAPIToken(ctx, tp, "x", domain.RoleViewer, 0); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("token minted a token: %v", err)
	}
	if err := svc.RevokeAPIToken(ctx, p, ro.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AuthenticateAPIToken(ctx, ro.Token); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatal("revoked token still valid")
	}
}

func TestDestinationSecretsStayEncryptedAndHeadersMerge(t *testing.T) {
	svc := newService(t)
	d, err := svc.CreateDestination(ctx, admin, domain.DestinationInput{Name: "d", URL: "http://127.0.0.1:9/x", Enabled: true,
		Headers: []domain.Header{{Name: "Authorization", Value: "Bearer one"}, {Name: "X-Tenant", Value: "t1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(d.HeaderCipher, []byte("Bearer one")) || bytes.Contains(d.SecretCipher, []byte(d.Secret)) {
		t.Fatal("secrets stored in plaintext")
	}
	// Edit: keep Authorization (blank value), change X-Tenant, drop nothing else.
	_, err = svc.UpdateDestination(ctx, admin, d.ID, domain.DestinationInput{Name: "d", URL: "http://127.0.0.1:9/x", Enabled: true,
		Headers: []domain.Header{{Name: "Authorization"}, {Name: "X-Tenant", Value: "t2"}}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Destination(ctx, admin, d.ID)
	req, err := service.BuildRequest(boxFor(t), got.HeaderCipher, got.SecretCipher)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"Authorization": "Bearer one", "X-Tenant": "t2"}
	if len(req.Headers) != 2 {
		t.Fatalf("headers = %v", req.Headers)
	}
	for _, h := range req.Headers {
		if want[h[0]] != h[1] {
			t.Errorf("%s = %q, want %q", h[0], h[1], want[h[0]])
		}
	}
	if string(req.Secret) != d.Secret {
		t.Error("signing secret did not round-trip")
	}
}

func TestDestinationURLMustBePublic(t *testing.T) {
	a := testutil.App(t, func(c *config.Config) { c.SSRFAllow = nil })
	var ve *domain.ValidationError
	for _, u := range []string{"http://127.0.0.1/x", "http://localhost/x", "http://169.254.169.254/", "http://10.0.0.1/", "http://[::1]/"} {
		_, err := a.Service.CreateDestination(ctx, admin, domain.DestinationInput{Name: "d", URL: u})
		if !errors.As(err, &ve) || ve.Field != "url" {
			t.Errorf("%s: expected url validation error, got %v", u, err)
		}
	}
}

func TestReplayRules(t *testing.T) {
	svc := newService(t)
	d, _ := svc.CreateDestination(ctx, admin, domain.DestinationInput{Name: "d", URL: "http://127.0.0.1:9/x", Enabled: true})
	src, _ := svc.CreateSource(ctx, admin, domain.SourceInput{Name: "s", Enabled: true, SignatureMode: domain.SignatureNone, DestinationIDs: []int64{d.ID}})
	out, _ := ingest(svc, src.IngestToken, []byte("{}"), nil)
	list, _, _ := svc.ListDeliveries(ctx, admin, service.DeliveryFilter{EventID: out.EventID}, service.Page{})
	orig := list[0]

	if _, err := svc.ReplayDelivery(ctx, admin, orig.ID, ""); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("replaying an in-flight delivery: %v", err)
	}
	res, err := svc.ReplayDeliveries(ctx, admin, []string{orig.ID, "dlv_missing"}, "bulk")
	if err != nil || len(res.Replayed) != 0 || len(res.Skipped) != 2 {
		t.Fatalf("bulk replay of non-failed deliveries: %+v %v", res, err)
	}
	ev, err := svc.ReplayEvent(ctx, admin, out.EventID, d.ID, "manual")
	if err != nil || !ev.IsReplay() || ev.ReplayOf != "" {
		t.Fatalf("event replay: %+v %v", ev, err)
	}
	if _, err := svc.ReplayEvent(ctx, admin, "evt_missing", d.ID, ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown event: %v", err)
	}
}

func boxFor(t *testing.T) *secretbox.Box {
	b, err := secretbox.New(testutil.Key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
