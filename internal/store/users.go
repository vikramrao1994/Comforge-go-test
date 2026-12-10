package store

import (
	"context"
	"crypto/sha256"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/vikramrao1994/hookrelay/internal/domain"
)

const userCols = `id, email, name, role, password_hash, created_at, last_login_at`

func scanUser(row pgx.Row) (*domain.User, error) {
	u := &domain.User{}
	var role string
	if err := row.Scan(&u.ID, &u.Email, &u.Name, &role, &u.PasswordHash, &u.CreatedAt, &u.LastLoginAt); err != nil {
		return nil, mapErr(err)
	}
	u.Role = domain.Role(role)
	return u, nil
}

// CreateUser inserts a user.
func (s *Store) CreateUser(ctx context.Context, u *domain.User) error {
	err := s.pool.QueryRow(ctx,
		`INSERT INTO users (email, name, role, password_hash) VALUES ($1, $2, $3, $4) RETURNING id, created_at`,
		u.Email, u.Name, string(u.Role), u.PasswordHash).Scan(&u.ID, &u.CreatedAt)
	return mapErr(err)
}

// CountUsers returns the number of users.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return n, err
}

// UserByEmail looks a user up case-insensitively.
func (s *Store) UserByEmail(ctx context.Context, email string) (*domain.User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE lower(email) = lower($1)`, email))
}

// UserByID loads a user.
func (s *Store) UserByID(ctx context.Context, id int64) (*domain.User, error) {
	return scanUser(s.pool.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = $1`, id))
}

// ListUsers returns all users ordered by email.
func (s *Store) ListUsers(ctx context.Context) ([]*domain.User, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+userCols+` FROM users ORDER BY lower(email)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UpdateUserPassword sets a new password hash and revokes other sessions.
func (s *Store) UpdateUserPassword(ctx context.Context, userID int64, hash string, keepSessionID int64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1`, userID, hash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		_, err = tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND id <> $2`, userID, keepSessionID)
		return err
	})
}

// UpdateUserRole changes a user's role. It refuses to demote the last admin.
func (s *Store) UpdateUserRole(ctx context.Context, userID int64, role domain.Role) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if role != domain.RoleAdmin {
			if err := ensureAnotherAdmin(ctx, tx, userID); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE users SET role = $2, updated_at = now() WHERE id = $1`, userID, string(role))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

// DeleteUser removes a user. It refuses to delete the last admin.
func (s *Store) DeleteUser(ctx context.Context, userID int64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if err := ensureAnotherAdmin(ctx, tx, userID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, userID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return nil
	})
}

func ensureAnotherAdmin(ctx context.Context, tx pgx.Tx, userID int64) error {
	// Lock admin rows so two concurrent demotions cannot both succeed.
	rows, err := tx.Query(ctx, `SELECT id FROM users WHERE role = 'admin' FOR UPDATE`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if id != userID {
			return nil
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return domain.Invalid("role", "at least one admin must remain")
}

// HashToken returns the SHA-256 digest stored for session and API tokens.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// CreateSession stores a new session.
func (s *Store) CreateSession(ctx context.Context, userID int64, token, csrf, ip, ua string, expires time.Time) (int64, error) {
	var id int64
	err := s.pool.QueryRow(ctx,
		`INSERT INTO sessions (user_id, token_hash, csrf_token, ip, user_agent, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		userID, HashToken(token), csrf, ip, ua, expires).Scan(&id)
	if err != nil {
		return 0, err
	}
	_, err = s.pool.Exec(ctx, `UPDATE users SET last_login_at = now() WHERE id = $1`, userID)
	return id, err
}

// SessionPrincipal resolves a session token, enforcing absolute and idle
// expiry, and refreshes last_seen_at (at most once a minute).
func (s *Store) SessionPrincipal(ctx context.Context, token string, idle time.Duration) (*domain.Principal, error) {
	p := &domain.Principal{}
	var role string
	err := s.pool.QueryRow(ctx,
		`UPDATE sessions s SET last_seen_at = CASE WHEN s.last_seen_at < now() - interval '1 minute' THEN now() ELSE s.last_seen_at END
		   FROM users u
		  WHERE s.token_hash = $1 AND u.id = s.user_id AND s.expires_at > now() AND s.last_seen_at > now() - make_interval(secs => $2)
		 RETURNING s.id, s.csrf_token, u.id, u.email, u.role`,
		HashToken(token), idle.Seconds()).Scan(&p.SessionID, &p.CSRFToken, &p.UserID, &p.Email, &role)
	if err != nil {
		return nil, mapErr(err)
	}
	p.Role = domain.Role(role)
	return p, nil
}

// DeleteSession removes a session by token.
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, HashToken(token))
	return err
}

// CreateAPIToken stores a token hash.
func (s *Store) CreateAPIToken(ctx context.Context, t *domain.APIToken, token string) error {
	err := s.pool.QueryRow(ctx,
		`INSERT INTO api_tokens (user_id, name, prefix, token_hash, scope, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6) RETURNING id, created_at`,
		t.UserID, t.Name, t.Prefix, HashToken(token), string(t.Scope), t.ExpiresAt).Scan(&t.ID, &t.CreatedAt)
	return mapErr(err)
}

// ListAPITokens lists a user's tokens.
func (s *Store) ListAPITokens(ctx context.Context, userID int64) ([]*domain.APIToken, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, user_id, name, prefix, scope, created_at, last_used_at, expires_at
		   FROM api_tokens WHERE user_id = $1 ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.APIToken
	for rows.Next() {
		t := &domain.APIToken{}
		var scope string
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &scope, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt); err != nil {
			return nil, err
		}
		t.Scope = domain.Role(scope)
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteAPIToken revokes a token owned by userID.
func (s *Store) DeleteAPIToken(ctx context.Context, userID, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM api_tokens WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// APITokenPrincipal resolves a bearer token. The effective role is the lower
// of the token scope and the owner's current role.
func (s *Store) APITokenPrincipal(ctx context.Context, token string) (*domain.Principal, error) {
	p := &domain.Principal{}
	var scope, role string
	err := s.pool.QueryRow(ctx,
		`UPDATE api_tokens t SET last_used_at = now()
		   FROM users u
		  WHERE t.token_hash = $1 AND u.id = t.user_id AND (t.expires_at IS NULL OR t.expires_at > now())
		 RETURNING t.id, u.id, u.email, t.scope, u.role`,
		HashToken(token)).Scan(&p.TokenID, &p.UserID, &p.Email, &scope, &role)
	if err != nil {
		return nil, mapErr(err)
	}
	p.Role = domain.RoleViewer
	if scope == "admin" && role == "admin" {
		p.Role = domain.RoleAdmin
	}
	return p, nil
}

// DeleteExpiredSessions removes expired sessions.
func (s *Store) DeleteExpiredSessions(ctx context.Context, idle time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM sessions WHERE expires_at < now() OR last_seen_at < now() - make_interval(secs => $1)`, idle.Seconds())
	return tag.RowsAffected(), err
}
