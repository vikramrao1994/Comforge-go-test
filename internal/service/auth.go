package service

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/password"
)

// ErrInvalidCredentials is returned for any failed login, without saying
// whether the email exists.
var ErrInvalidCredentials = errors.New("invalid email or password")

// Login verifies credentials and creates a session. It returns the session
// token (to be set as a cookie) and the principal.
func (s *Service) Login(ctx context.Context, email, pw, ip, userAgent string) (string, *domain.Principal, error) {
	u, err := s.store.UserByEmail(ctx, strings.TrimSpace(email))
	if errors.Is(err, domain.ErrNotFound) {
		password.VerifyDummy(pw)
		return "", nil, ErrInvalidCredentials
	}
	if err != nil {
		return "", nil, err
	}
	if err := password.Verify(pw, u.PasswordHash); err != nil {
		return "", nil, ErrInvalidCredentials
	}
	token := randomToken(32)
	csrf := randomToken(20)
	if len(userAgent) > 256 {
		userAgent = userAgent[:256]
	}
	id, err := s.store.CreateSession(ctx, u.ID, token, csrf, ip, userAgent, s.now().Add(s.opt.SessionTTL))
	if err != nil {
		return "", nil, err
	}
	return token, &domain.Principal{UserID: u.ID, Email: u.Email, Role: u.Role, SessionID: id, CSRFToken: csrf}, nil
}

// Logout deletes the session.
func (s *Service) Logout(ctx context.Context, token string) error {
	return s.store.DeleteSession(ctx, token)
}

// AuthenticateSession resolves a session cookie value.
func (s *Service) AuthenticateSession(ctx context.Context, token string) (*domain.Principal, error) {
	if token == "" || len(token) > 128 {
		return nil, domain.ErrUnauthorized
	}
	p, err := s.store.SessionPrincipal(ctx, token, s.opt.SessionIdle)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrUnauthorized
	}
	return p, err
}

// APITokenPrefix starts every API token.
const APITokenPrefix = "hr_"

// AuthenticateAPIToken resolves a bearer token.
func (s *Service) AuthenticateAPIToken(ctx context.Context, token string) (*domain.Principal, error) {
	if !strings.HasPrefix(token, APITokenPrefix) || len(token) > 128 {
		return nil, domain.ErrUnauthorized
	}
	p, err := s.store.APITokenPrincipal(ctx, token)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrUnauthorized
	}
	return p, err
}

// UserInput describes a user to create.
type UserInput struct {
	Email    string
	Name     string
	Role     domain.Role
	Password string
}

func (in *UserInput) normalize() error {
	in.Email = strings.TrimSpace(in.Email)
	in.Name = strings.TrimSpace(in.Name)
	if a, err := mail.ParseAddress(in.Email); err != nil || a.Address != in.Email {
		return domain.Invalid("email", "must be a valid email address")
	}
	if len(in.Name) > 100 {
		return domain.Invalid("name", "must be at most 100 characters")
	}
	if in.Role == "" {
		in.Role = domain.RoleViewer
	}
	if !in.Role.Valid() {
		return domain.Invalid("role", "must be admin or viewer")
	}
	if err := password.Validate(in.Password); err != nil {
		return domain.Invalid("password", "%s", err.Error())
	}
	return nil
}

// CreateUser adds a user. actor may be nil only for bootstrap/CLI use via
// BootstrapAdmin.
func (s *Service) CreateUser(ctx context.Context, actor *domain.Principal, in UserInput) (*domain.User, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	return s.createUser(ctx, in)
}

func (s *Service) createUser(ctx context.Context, in UserInput) (*domain.User, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	hash, err := password.Hash(in.Password, s.opt.PasswordParams)
	if err != nil {
		return nil, err
	}
	u := &domain.User{Email: in.Email, Name: in.Name, Role: in.Role, PasswordHash: hash}
	if err := s.store.CreateUser(ctx, u); err != nil {
		return nil, err
	}
	return u, nil
}

// CreateUserCLI creates a user from a trusted operator context (the CLI).
func (s *Service) CreateUserCLI(ctx context.Context, in UserInput) (*domain.User, error) {
	return s.createUser(ctx, in)
}

// BootstrapAdmin creates the first admin when no users exist. It reports
// whether a user was created.
func (s *Service) BootstrapAdmin(ctx context.Context, email, pw string) (bool, error) {
	n, err := s.store.CountUsers(ctx)
	if err != nil || n > 0 {
		return false, err
	}
	_, err = s.createUser(ctx, UserInput{Email: email, Name: "Administrator", Role: domain.RoleAdmin, Password: pw})
	if errors.Is(err, domain.ErrConflict) {
		return false, nil // another instance won the race
	}
	return err == nil, err
}

// CountUsers returns how many users exist.
func (s *Service) CountUsers(ctx context.Context) (int, error) { return s.store.CountUsers(ctx) }

// ListUsers lists users (admins only: it exposes other users' emails).
func (s *Service) ListUsers(ctx context.Context, actor *domain.Principal) ([]*domain.User, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	return s.store.ListUsers(ctx)
}

// CurrentUser loads the actor's user record.
func (s *Service) CurrentUser(ctx context.Context, actor *domain.Principal) (*domain.User, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	return s.store.UserByID(ctx, actor.UserID)
}

// SetUserRole changes a user's role.
func (s *Service) SetUserRole(ctx context.Context, actor *domain.Principal, userID int64, role domain.Role) error {
	if err := requireWrite(actor); err != nil {
		return err
	}
	if !role.Valid() {
		return domain.Invalid("role", "must be admin or viewer")
	}
	return s.store.UpdateUserRole(ctx, userID, role)
}

// DeleteUser removes a user. Users cannot delete themselves.
func (s *Service) DeleteUser(ctx context.Context, actor *domain.Principal, userID int64) error {
	if err := requireWrite(actor); err != nil {
		return err
	}
	if actor.UserID == userID {
		return domain.Invalid("", "you cannot delete your own account")
	}
	return s.store.DeleteUser(ctx, userID)
}

// ChangePassword updates the actor's password after verifying the current
// one, and signs out their other sessions.
func (s *Service) ChangePassword(ctx context.Context, actor *domain.Principal, current, next string) error {
	if err := requireRead(actor); err != nil {
		return err
	}
	u, err := s.store.UserByID(ctx, actor.UserID)
	if err != nil {
		return err
	}
	if err := password.Verify(current, u.PasswordHash); err != nil {
		return domain.Invalid("current_password", "is incorrect")
	}
	if err := password.Validate(next); err != nil {
		return domain.Invalid("new_password", "%s", err.Error())
	}
	hash, err := password.Hash(next, s.opt.PasswordParams)
	if err != nil {
		return err
	}
	return s.store.UpdateUserPassword(ctx, u.ID, hash, actor.SessionID)
}

// CreatedToken is a new API token; Token is shown exactly once.
type CreatedToken struct {
	*domain.APIToken
	Token string
}

// CreateAPIToken issues a token for the actor. Viewers may only create
// read-only tokens.
func (s *Service) CreateAPIToken(ctx context.Context, actor *domain.Principal, name string, scope domain.Role, ttl time.Duration) (*CreatedToken, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	if actor.TokenID != 0 {
		return nil, domain.ErrForbidden // tokens cannot mint tokens
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return nil, domain.Invalid("name", "is required (at most 100 characters)")
	}
	if !scope.Valid() {
		return nil, domain.Invalid("scope", "must be admin or viewer")
	}
	if scope == domain.RoleAdmin && !actor.CanWrite() {
		return nil, domain.ErrForbidden
	}
	token := APITokenPrefix + randomToken(32)
	t := &domain.APIToken{UserID: actor.UserID, Name: name, Prefix: token[:len(APITokenPrefix)+8], Scope: scope}
	if ttl > 0 {
		exp := s.now().Add(ttl)
		t.ExpiresAt = &exp
	}
	if err := s.store.CreateAPIToken(ctx, t, token); err != nil {
		return nil, err
	}
	return &CreatedToken{APIToken: t, Token: token}, nil
}

// ListAPITokens lists the actor's tokens.
func (s *Service) ListAPITokens(ctx context.Context, actor *domain.Principal) ([]*domain.APIToken, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	return s.store.ListAPITokens(ctx, actor.UserID)
}

// RevokeAPIToken deletes one of the actor's tokens.
func (s *Service) RevokeAPIToken(ctx context.Context, actor *domain.Principal, id int64) error {
	if err := requireRead(actor); err != nil {
		return err
	}
	return s.store.DeleteAPIToken(ctx, actor.UserID, id)
}
