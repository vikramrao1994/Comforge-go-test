package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/vikramrao1994/hookrelay/internal/domain"
)

const destinationCols = `d.id, d.name, d.url, d.description, d.enabled, d.timeout_ms, d.max_attempts,
	d.initial_backoff_ms, d.max_backoff_ms, d.max_in_flight, d.header_names, d.headers_ciphertext,
	d.secret_ciphertext, d.secret_hint, d.created_at, d.updated_at,
	coalesce((SELECT array_agg(source_id ORDER BY source_id) FROM source_destinations sd WHERE sd.destination_id = d.id), '{}')`

func scanDestination(row pgx.Row, extra ...any) (*domain.Destination, error) {
	d := &domain.Destination{}
	var timeout, initial, maxB int64
	dest := []any{&d.ID, &d.Name, &d.URL, &d.Description, &d.Enabled, &timeout, &d.Retry.MaxAttempts,
		&initial, &maxB, &d.MaxInFlight, &d.HeaderNames, &d.HeaderCipher,
		&d.SecretCipher, &d.SecretHint, &d.CreatedAt, &d.UpdatedAt, &d.SourceIDs}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return nil, mapErr(err)
	}
	d.Timeout = time.Duration(timeout) * time.Millisecond
	d.Retry.InitialBackoff = time.Duration(initial) * time.Millisecond
	d.Retry.MaxBackoff = time.Duration(maxB) * time.Millisecond
	return d, nil
}

// CreateDestination inserts a destination and its source links.
func (s *Store) CreateDestination(ctx context.Context, d *domain.Destination) error {
	return mapErr(s.tx(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx,
			`INSERT INTO destinations (name, url, description, enabled, timeout_ms, max_attempts, initial_backoff_ms,
			                           max_backoff_ms, max_in_flight, header_names, headers_ciphertext, secret_ciphertext, secret_hint)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id, created_at, updated_at`,
			d.Name, d.URL, d.Description, d.Enabled, d.Timeout.Milliseconds(), d.Retry.MaxAttempts,
			d.Retry.InitialBackoff.Milliseconds(), d.Retry.MaxBackoff.Milliseconds(), d.MaxInFlight,
			nonNil(d.HeaderNames), d.HeaderCipher, d.SecretCipher, d.SecretHint).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
		if err != nil {
			return err
		}
		return setLinks(ctx, tx, "destination_id", d.ID, d.SourceIDs)
	}))
}

// UpdateDestination saves editable fields; headers only when HeadersUpdated.
func (s *Store) UpdateDestination(ctx context.Context, d *domain.Destination) error {
	return mapErr(s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE destinations SET name = $2, url = $3, description = $4, enabled = $5, timeout_ms = $6,
			        max_attempts = $7, initial_backoff_ms = $8, max_backoff_ms = $9, max_in_flight = $10,
			        header_names = CASE WHEN $13 THEN $11 ELSE header_names END,
			        headers_ciphertext = CASE WHEN $13 THEN $12 ELSE headers_ciphertext END,
			        updated_at = now()
			  WHERE id = $1`,
			d.ID, d.Name, d.URL, d.Description, d.Enabled, d.Timeout.Milliseconds(), d.Retry.MaxAttempts,
			d.Retry.InitialBackoff.Milliseconds(), d.Retry.MaxBackoff.Milliseconds(), d.MaxInFlight,
			nonNil(d.HeaderNames), d.HeaderCipher, d.HeadersUpdated)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.ErrNotFound
		}
		return setLinks(ctx, tx, "destination_id", d.ID, d.SourceIDs)
	}))
}

// SetDestinationEnabled toggles a destination. Disabled destinations keep
// their queued deliveries; workers skip them until re-enabled.
func (s *Store) SetDestinationEnabled(ctx context.Context, id int64, enabled bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE destinations SET enabled = $2, updated_at = now() WHERE id = $1`, id, enabled)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	if enabled {
		_, err = s.pool.Exec(ctx, `SELECT pg_notify('hookrelay_deliveries', '')`)
	}
	return err
}

// RotateDestinationSecret replaces the outbound signing secret.
func (s *Store) RotateDestinationSecret(ctx context.Context, id int64, cipher []byte, hint string) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE destinations SET secret_ciphertext = $2, secret_hint = $3, updated_at = now() WHERE id = $1`, id, cipher, hint)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// DeleteDestination removes a destination and its deliveries.
func (s *Store) DeleteDestination(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM destinations WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// DestinationByID loads a destination.
func (s *Store) DestinationByID(ctx context.Context, id int64) (*domain.Destination, error) {
	return scanDestination(s.pool.QueryRow(ctx, `SELECT `+destinationCols+` FROM destinations d WHERE d.id = $1`, id))
}

// DestinationStats summarizes recent delivery outcomes.
type DestinationStats struct {
	Succeeded     int
	Failed        int
	Queued        int // pending + retrying + processing (current)
	AvgDurationMS float64
	P95DurationMS float64
	LastSuccessAt *time.Time
	LastFailureAt *time.Time
}

// SuccessRate returns succeeded / completed, or -1 when nothing completed.
func (s DestinationStats) SuccessRate() float64 {
	if s.Succeeded+s.Failed == 0 {
		return -1
	}
	return float64(s.Succeeded) / float64(s.Succeeded+s.Failed)
}

// DestinationSummary is a destination with statistics.
type DestinationSummary struct {
	*domain.Destination
	Stats DestinationStats
}

const destinationStatsCols = `,
	(SELECT count(*) FROM deliveries x WHERE x.destination_id = d.id AND x.status = 'succeeded' AND x.completed_at > $1),
	(SELECT count(*) FROM deliveries x WHERE x.destination_id = d.id AND x.status = 'failed' AND x.completed_at > $1),
	(SELECT count(*) FROM deliveries x WHERE x.destination_id = d.id AND x.status IN ('pending', 'retrying', 'processing')),
	(SELECT coalesce(avg(a.duration_ms), 0) FROM delivery_attempts a JOIN deliveries x ON x.id = a.delivery_id
	  WHERE x.destination_id = d.id AND a.started_at > $1),
	(SELECT coalesce(percentile_cont(0.95) WITHIN GROUP (ORDER BY a.duration_ms), 0) FROM delivery_attempts a
	   JOIN deliveries x ON x.id = a.delivery_id WHERE x.destination_id = d.id AND a.started_at > $1),
	(SELECT max(completed_at) FROM deliveries x WHERE x.destination_id = d.id AND x.status = 'succeeded'),
	(SELECT max(completed_at) FROM deliveries x WHERE x.destination_id = d.id AND x.status = 'failed')`

func scanDestinationSummary(row pgx.Row) (*DestinationSummary, error) {
	sum := &DestinationSummary{}
	st := &sum.Stats
	d, err := scanDestination(row, &st.Succeeded, &st.Failed, &st.Queued, &st.AvgDurationMS, &st.P95DurationMS,
		&st.LastSuccessAt, &st.LastFailureAt)
	if err != nil {
		return nil, err
	}
	sum.Destination = d
	return sum, nil
}

// ListDestinations returns destinations with statistics since `since`.
func (s *Store) ListDestinations(ctx context.Context, q string, since time.Time) ([]*DestinationSummary, error) {
	a := args{since}
	where := ""
	if q != "" {
		p := a.add(escapeLike(q))
		where = ` WHERE d.name ILIKE '%' || ` + p + ` || '%' OR d.url ILIKE '%' || ` + p + ` || '%'`
	}
	rows, err := s.pool.Query(ctx, `SELECT `+destinationCols+destinationStatsCols+` FROM destinations d`+where+` ORDER BY lower(d.name)`, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*DestinationSummary
	for rows.Next() {
		sum, err := scanDestinationSummary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sum)
	}
	return out, rows.Err()
}

// DestinationSummaryByID loads one destination with statistics.
func (s *Store) DestinationSummaryByID(ctx context.Context, id int64, since time.Time) (*DestinationSummary, error) {
	return scanDestinationSummary(s.pool.QueryRow(ctx,
		`SELECT `+destinationCols+destinationStatsCols+` FROM destinations d WHERE d.id = $2`, since, id))
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
