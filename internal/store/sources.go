package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/vikramrao1994/hookrelay/internal/domain"
)

const sourceCols = `s.id, s.name, s.description, s.ingest_token, s.signature_mode, s.signature_header,
	s.idempotency_header, s.enabled, s.secret_hint, s.secret_rotated_at, s.secret_ciphertext,
	s.previous_secret_ciphertext, s.previous_secret_expires_at, s.created_at, s.updated_at,
	coalesce((SELECT array_agg(destination_id ORDER BY destination_id) FROM source_destinations sd WHERE sd.source_id = s.id), '{}')`

func scanSource(row pgx.Row) (*domain.Source, error) {
	src := &domain.Source{}
	var mode string
	err := row.Scan(&src.ID, &src.Name, &src.Description, &src.IngestToken, &mode, &src.SignatureHeader,
		&src.IdempotencyHeader, &src.Enabled, &src.SecretHint, &src.SecretRotatedAt, &src.SecretCiphertext,
		&src.PreviousSecretCiphertext, &src.PreviousSecretExpiresAt, &src.CreatedAt, &src.UpdatedAt, &src.DestinationIDs)
	if err != nil {
		return nil, mapErr(err)
	}
	src.SignatureMode = domain.SignatureMode(mode)
	return src, nil
}

// CreateSource inserts a source and its destination links.
func (s *Store) CreateSource(ctx context.Context, src *domain.Source) error {
	return mapErr(s.tx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx,
			`INSERT INTO sources (name, description, ingest_token, signature_mode, signature_header, idempotency_header,
			                      secret_ciphertext, secret_hint, enabled)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id, created_at, updated_at, secret_rotated_at`,
			src.Name, src.Description, src.IngestToken, string(src.SignatureMode), src.SignatureHeader, src.IdempotencyHeader,
			src.SecretCiphertext, src.SecretHint, src.Enabled).Scan(&src.ID, &src.CreatedAt, &src.UpdatedAt, &src.SecretRotatedAt)
		if err != nil {
			return err
		}
		return setLinks(ctx, tx, "source_id", src.ID, src.DestinationIDs)
	}))
}

// UpdateSource saves editable fields and destination links.
func (s *Store) UpdateSource(ctx context.Context, src *domain.Source) error {
	return mapErr(s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE sources SET name = $2, description = $3, signature_mode = $4, signature_header = $5,
			        idempotency_header = $6, enabled = $7, updated_at = now() WHERE id = $1`,
			src.ID, src.Name, src.Description, string(src.SignatureMode), src.SignatureHeader, src.IdempotencyHeader, src.Enabled)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return setLinks(ctx, tx, "source_id", src.ID, src.DestinationIDs)
	}))
}

// SetSourceEnabled toggles a source.
func (s *Store) SetSourceEnabled(ctx context.Context, id int64, enabled bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE sources SET enabled = $2, updated_at = now() WHERE id = $1`, id, enabled)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// RotateSourceSecret replaces the signing secret. The previous secret stays
// valid until graceUntil (nil = immediately invalid).
func (s *Store) RotateSourceSecret(ctx context.Context, id int64, cipher []byte, hint string, graceUntil *time.Time) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE sources SET
		        previous_secret_ciphertext = CASE WHEN $4::timestamptz IS NULL THEN NULL ELSE secret_ciphertext END,
		        previous_secret_expires_at = $4,
		        secret_ciphertext = $2, secret_hint = $3, secret_rotated_at = now(), updated_at = now()
		  WHERE id = $1`, id, cipher, hint, graceUntil)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// DeleteSource removes a source and (by cascade) its events and deliveries.
func (s *Store) DeleteSource(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sources WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// SourceByID loads a source.
func (s *Store) SourceByID(ctx context.Context, id int64) (*domain.Source, error) {
	return scanSource(s.pool.QueryRow(ctx, `SELECT `+sourceCols+` FROM sources s WHERE s.id = $1`, id))
}

// SourceByToken loads a source by its ingestion token.
func (s *Store) SourceByToken(ctx context.Context, token string) (*domain.Source, error) {
	return scanSource(s.pool.QueryRow(ctx, `SELECT `+sourceCols+` FROM sources s WHERE s.ingest_token = $1`, token))
}

// SourceSummary adds counters to a source for list views.
type SourceSummary struct {
	*domain.Source
	Events24h    int
	LastEventAt  *time.Time
	Destinations int
}

// ListSources returns sources with activity counters, optionally filtered by
// a name search.
func (s *Store) ListSources(ctx context.Context, q string) ([]*SourceSummary, error) {
	var a args
	where := ""
	if q != "" {
		where = ` WHERE s.name ILIKE '%' || ` + a.add(escapeLike(q)) + ` || '%'`
	}
	rows, err := s.pool.Query(ctx, `SELECT `+sourceCols+`,
		(SELECT count(*) FROM events e WHERE e.source_id = s.id AND e.received_at > now() - interval '24 hours'),
		(SELECT max(received_at) FROM events e WHERE e.source_id = s.id)
		FROM sources s`+where+` ORDER BY lower(s.name)`, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SourceSummary
	for rows.Next() {
		sum := &SourceSummary{Source: &domain.Source{}}
		var mode string
		src := sum.Source
		if err := rows.Scan(&src.ID, &src.Name, &src.Description, &src.IngestToken, &mode, &src.SignatureHeader,
			&src.IdempotencyHeader, &src.Enabled, &src.SecretHint, &src.SecretRotatedAt, &src.SecretCiphertext,
			&src.PreviousSecretCiphertext, &src.PreviousSecretExpiresAt, &src.CreatedAt, &src.UpdatedAt, &src.DestinationIDs,
			&sum.Events24h, &sum.LastEventAt); err != nil {
			return nil, err
		}
		src.SignatureMode = domain.SignatureMode(mode)
		sum.Destinations = len(src.DestinationIDs)
		out = append(out, sum)
	}
	return out, rows.Err()
}

// setLinks replaces source↔destination links for one side.
func setLinks(ctx context.Context, tx pgx.Tx, col string, id int64, others []int64) error {
	if others == nil {
		return nil
	}
	other := "destination_id"
	if col == "destination_id" {
		other = "source_id"
	}
	if _, err := tx.Exec(ctx, `DELETE FROM source_destinations WHERE `+col+` = $1 AND NOT (`+other+` = ANY($2))`, id, others); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO source_destinations (`+col+`, `+other+`)
		SELECT $1, unnest($2::bigint[]) ON CONFLICT DO NOTHING`, id, others)
	return err
}

func escapeLike(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r == '%' || r == '_' || r == '\\' {
			out = append(out, '\\')
		}
		out = append(out, r)
	}
	return string(out)
}
