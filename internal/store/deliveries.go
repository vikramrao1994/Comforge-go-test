package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/vikramrao1994/hookrelay/internal/domain"
)

const deliveryCols = `d.id, d.event_id, d.destination_id, dst.name, e.source_id, s.name, d.status, d.attempt_count,
	d.max_attempts, d.next_attempt_at, d.last_status_code, d.last_error, d.last_duration_ms,
	coalesce(d.replay_of, ''), d.replay_id, d.created_at, d.updated_at, d.completed_at`

const deliveryJoins = ` FROM deliveries d
	JOIN destinations dst ON dst.id = d.destination_id
	JOIN events e ON e.id = d.event_id
	JOIN sources s ON s.id = e.source_id`

func scanDelivery(row pgx.Row) (*domain.Delivery, error) {
	d := &domain.Delivery{}
	var status string
	err := row.Scan(&d.ID, &d.EventID, &d.DestinationID, &d.DestinationName, &d.SourceID, &d.SourceName, &status,
		&d.AttemptCount, &d.MaxAttempts, &d.NextAttemptAt, &d.LastStatusCode, &d.LastError, &d.LastDurationMS,
		&d.ReplayOf, &d.ReplayID, &d.CreatedAt, &d.UpdatedAt, &d.CompletedAt)
	if err != nil {
		return nil, mapErr(err)
	}
	d.Status = domain.DeliveryStatus(status)
	return d, nil
}

// DeliveryFilter narrows delivery listings.
type DeliveryFilter struct {
	SourceID      int64
	DestinationID int64
	EventID       string
	Statuses      []domain.DeliveryStatus
	From, To      *time.Time
	Query         string // delivery or event id
	ReplaysOnly   bool
	NotReplayed   bool // exclude deliveries that already have a replay
}

func (f DeliveryFilter) where(a *args) string {
	var conds []string
	if f.SourceID > 0 {
		conds = append(conds, "e.source_id = "+a.add(f.SourceID))
	}
	if f.DestinationID > 0 {
		conds = append(conds, "d.destination_id = "+a.add(f.DestinationID))
	}
	if f.EventID != "" {
		conds = append(conds, "d.event_id = "+a.add(f.EventID))
	}
	if len(f.Statuses) > 0 {
		ss := make([]string, len(f.Statuses))
		for i, st := range f.Statuses {
			ss[i] = string(st)
		}
		conds = append(conds, "d.status = ANY("+a.add(ss)+")")
	}
	if f.From != nil {
		conds = append(conds, "d.created_at >= "+a.add(*f.From))
	}
	if f.To != nil {
		conds = append(conds, "d.created_at < "+a.add(*f.To))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		p := a.add(q)
		conds = append(conds, "(d.id = "+p+" OR d.event_id = "+p+")")
	}
	if f.ReplaysOnly {
		conds = append(conds, "d.replay_id IS NOT NULL")
	}
	if f.NotReplayed {
		conds = append(conds, "NOT EXISTS (SELECT 1 FROM deliveries r WHERE r.replay_of = d.id)")
	}
	if len(conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(conds, " AND ")
}

// ListDeliveries returns a page of deliveries, newest first.
func (s *Store) ListDeliveries(ctx context.Context, f DeliveryFilter, p Page) (out []*domain.Delivery, hasMore bool, err error) {
	p = p.Normalize()
	var a args
	where := f.where(&a)
	rows, err := s.pool.Query(ctx, `SELECT `+deliveryCols+deliveryJoins+where+
		` ORDER BY d.created_at DESC, d.id DESC LIMIT `+a.add(p.Limit+1)+` OFFSET `+a.add(p.Offset), a...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, d)
	}
	if len(out) > p.Limit {
		return out[:p.Limit], true, rows.Err()
	}
	return out, false, rows.Err()
}

// DeliveryByID loads one delivery.
func (s *Store) DeliveryByID(ctx context.Context, id string) (*domain.Delivery, error) {
	return scanDelivery(s.pool.QueryRow(ctx, `SELECT `+deliveryCols+deliveryJoins+` WHERE d.id = $1`, id))
}

// AttemptsForDelivery returns attempts oldest first.
func (s *Store) AttemptsForDelivery(ctx context.Context, id string) ([]*domain.Attempt, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, delivery_id, attempt_number, started_at, duration_ms, status_code, error, response_headers,
		        response_body, retryable
		   FROM delivery_attempts WHERE delivery_id = $1 ORDER BY attempt_number`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.Attempt
	for rows.Next() {
		at := &domain.Attempt{}
		var hdr []byte
		if err := rows.Scan(&at.ID, &at.DeliveryID, &at.Number, &at.StartedAt, &at.DurationMS, &at.StatusCode, &at.Error,
			&hdr, &at.ResponseBody, &at.Retryable); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(hdr, &at.ResponseHeader)
		out = append(out, at)
	}
	return out, rows.Err()
}

// Job is a claimed delivery with everything a worker needs.
type Job struct {
	DeliveryID    string
	EventID       string
	Attempt       int // number of the attempt being made
	MaxAttempts   int
	DestinationID int64
	URL           string
	Timeout       time.Duration
	Retry         domain.RetryPolicy
	HeaderCipher  []byte
	SecretCipher  []byte
	ContentType   string
	Body          []byte
	SourceID      int64
	ReceivedAt    time.Time
	IsReplay      bool
}

// Claim leases up to limit due deliveries for worker. Deliveries of disabled
// destinations, and of destinations already at their in-flight limit, are
// skipped so one slow destination cannot monopolize the worker pool.
// SKIP LOCKED makes concurrent claims (across goroutines or instances)
// return disjoint rows. The in-flight limit is evaluated when the claim
// starts, so concurrent claimers can briefly exceed it by a few requests;
// the engine claims one delivery per call to keep that overshoot small.
func (s *Store) Claim(ctx context.Context, worker string, limit int, lease time.Duration) ([]*Job, error) {
	var jobs []*Job
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			WITH busy AS (
				SELECT destination_id, count(*) AS n FROM deliveries
				 WHERE status = 'processing' GROUP BY destination_id
			), candidates AS (
				SELECT d.id FROM deliveries d
				  JOIN destinations dst ON dst.id = d.destination_id
				  LEFT JOIN busy b ON b.destination_id = d.destination_id
				 WHERE d.status IN ('pending', 'retrying') AND d.next_attempt_at <= now()
				   AND dst.enabled AND coalesce(b.n, 0) < dst.max_in_flight
				 ORDER BY d.next_attempt_at
				 LIMIT $2
				 FOR UPDATE OF d SKIP LOCKED
			)
			UPDATE deliveries d SET status = 'processing', locked_by = $1,
			       locked_until = now() + make_interval(secs => $3) + dst.timeout_ms * interval '1 millisecond',
			       attempt_count = d.attempt_count + 1, updated_at = now()
			  FROM candidates c, destinations dst, events e
			 WHERE d.id = c.id AND dst.id = d.destination_id AND e.id = d.event_id
			RETURNING d.id, d.event_id, d.attempt_count, d.max_attempts, dst.id, dst.url, dst.timeout_ms,
			          dst.max_attempts, dst.initial_backoff_ms, dst.max_backoff_ms, dst.headers_ciphertext,
			          dst.secret_ciphertext, e.content_type, e.body, e.source_id, e.received_at, d.replay_id IS NOT NULL`,
			worker, limit, lease.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j := &Job{}
			var timeout, initial, maxB int64
			if err := rows.Scan(&j.DeliveryID, &j.EventID, &j.Attempt, &j.MaxAttempts, &j.DestinationID, &j.URL, &timeout,
				&j.Retry.MaxAttempts, &initial, &maxB, &j.HeaderCipher, &j.SecretCipher, &j.ContentType, &j.Body,
				&j.SourceID, &j.ReceivedAt, &j.IsReplay); err != nil {
				return err
			}
			j.Timeout = time.Duration(timeout) * time.Millisecond
			j.Retry.InitialBackoff = time.Duration(initial) * time.Millisecond
			j.Retry.MaxBackoff = time.Duration(maxB) * time.Millisecond
			jobs = append(jobs, j)
		}
		return rows.Err()
	})
	return jobs, err
}

// AttemptResult is what a worker records after an attempt.
type AttemptResult struct {
	Attempt    domain.Attempt
	Transition domain.Transition
	Worker     string
}

// Complete records an attempt and moves the delivery to its next state. It
// is a no-op (returns false) when the worker no longer holds the lease, e.g.
// because the reaper reclaimed it after a stall.
func (s *Store) Complete(ctx context.Context, r *AttemptResult) (bool, error) {
	held := false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		at := r.Attempt
		var completed any
		if r.Transition.Status.Terminal() {
			completed = time.Now()
		}
		tag, err := tx.Exec(ctx,
			`UPDATE deliveries SET status = $4, next_attempt_at = $5, locked_by = NULL, locked_until = NULL,
			        last_status_code = $6, last_error = $7, last_duration_ms = $8, completed_at = $9, updated_at = now()
			  WHERE id = $1 AND status = 'processing' AND locked_by = $2 AND attempt_count = $3`,
			at.DeliveryID, r.Worker, at.Number, string(r.Transition.Status), r.Transition.NextAttemptAt,
			at.StatusCode, at.Error, at.DurationMS, completed)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		held = true
		hdr, _ := json.Marshal(at.ResponseHeader)
		_, err = tx.Exec(ctx,
			`INSERT INTO delivery_attempts (delivery_id, attempt_number, started_at, duration_ms, status_code, error,
			                                response_headers, response_body, retryable, worker)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			at.DeliveryID, at.Number, at.StartedAt, at.DurationMS, at.StatusCode, at.Error, hdr, at.ResponseBody,
			at.Retryable, r.Worker)
		return err
	})
	return held, err
}

// Release returns a claimed delivery to the queue without recording an
// attempt (used during shutdown before a request was sent).
func (s *Store) Release(ctx context.Context, deliveryID, worker string, attempt int) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE deliveries SET status = CASE WHEN attempt_count > 1 THEN 'retrying' ELSE 'pending' END,
		        attempt_count = attempt_count - 1, next_attempt_at = now(), locked_by = NULL, locked_until = NULL, updated_at = now()
		  WHERE id = $1 AND status = 'processing' AND locked_by = $2 AND attempt_count = $3`,
		deliveryID, worker, attempt)
	return err
}

// RecoverExpired finds deliveries whose lease expired (the worker crashed or
// was killed mid-request), records the interrupted attempt and requeues them,
// or fails them when attempts are exhausted. It returns how many it handled.
func (s *Store) RecoverExpired(ctx context.Context, limit int) (int, error) {
	n := 0
	err := s.tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx,
			`SELECT id, attempt_count, max_attempts, coalesce(locked_by, ''), updated_at FROM deliveries
			  WHERE status = 'processing' AND locked_until < now()
			  ORDER BY locked_until LIMIT $1 FOR UPDATE SKIP LOCKED`, limit)
		if err != nil {
			return err
		}
		type exp struct {
			id        string
			attempt   int
			max       int
			worker    string
			claimedAt time.Time
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (exp, error) {
			var e exp
			return e, r.Scan(&e.id, &e.attempt, &e.max, &e.worker, &e.claimedAt)
		})
		if err != nil {
			return err
		}
		const msg = "attempt interrupted: worker stopped before recording a result (lease expired); the destination may have received this request"
		for _, e := range list {
			if _, err := tx.Exec(ctx,
				`INSERT INTO delivery_attempts (delivery_id, attempt_number, started_at, duration_ms, error, retryable, worker)
				 VALUES ($1, $2, $3, 0, $4, true, $5) ON CONFLICT (delivery_id, attempt_number) DO NOTHING`,
				e.id, e.attempt, e.claimedAt, msg, e.worker); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx,
				`UPDATE deliveries SET
				        status = CASE WHEN attempt_count >= max_attempts THEN 'failed' ELSE 'retrying' END,
				        next_attempt_at = CASE WHEN attempt_count >= max_attempts THEN NULL ELSE now() END,
				        completed_at = CASE WHEN attempt_count >= max_attempts THEN now() ELSE NULL END,
				        last_error = $2, last_status_code = NULL, locked_by = NULL, locked_until = NULL, updated_at = now()
				  WHERE id = $1`, e.id, msg); err != nil {
				return err
			}
			n++
		}
		if n > 0 {
			_, err = tx.Exec(ctx, `SELECT pg_notify($1, '')`, NotifyChannel)
		}
		return err
	})
	return n, err
}

// ReplayRequest asks for an event to be redelivered to a destination.
type ReplayRequest struct {
	EventID          string
	DestinationID    int64
	OriginalDelivery string // optional
	RequestedBy      int64
	Reason           string
}

// CreateReplay records a replay and schedules a new delivery for it. The
// original delivery and its attempts are left untouched.
func (s *Store) CreateReplay(ctx context.Context, r ReplayRequest) (*domain.Delivery, error) {
	var newID string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var maxAttempts int
		if err := tx.QueryRow(ctx, `SELECT max_attempts FROM destinations WHERE id = $1`, r.DestinationID).Scan(&maxAttempts); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE id = $1)`, r.EventID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return domain.ErrNotFound
		}
		var orig any
		if r.OriginalDelivery != "" {
			orig = r.OriginalDelivery
		}
		var requestedBy any
		if r.RequestedBy > 0 {
			requestedBy = r.RequestedBy
		}
		var replayID int64
		if err := tx.QueryRow(ctx,
			`INSERT INTO replays (event_id, destination_id, original_delivery_id, requested_by, reason)
			 VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			r.EventID, r.DestinationID, orig, requestedBy, r.Reason).Scan(&replayID); err != nil {
			return err
		}
		newID = domain.NewID("dlv", time.Now())
		if _, err := tx.Exec(ctx,
			`INSERT INTO deliveries (id, event_id, destination_id, status, max_attempts, next_attempt_at, replay_id, replay_of)
			 VALUES ($1, $2, $3, 'pending', $4, now(), $5, $6)`,
			newID, r.EventID, r.DestinationID, maxAttempts, replayID, orig); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `SELECT pg_notify($1, '')`, NotifyChannel)
		return err
	})
	if err != nil {
		return nil, mapErr(err)
	}
	return s.DeliveryByID(ctx, newID)
}

// ReplaysForEvent lists replays of an event, newest first.
func (s *Store) ReplaysForEvent(ctx context.Context, eventID string) ([]*domain.Replay, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT r.id, r.event_id, r.destination_id, coalesce(r.original_delivery_id, ''),
		        coalesce((SELECT d.id FROM deliveries d WHERE d.replay_id = r.id LIMIT 1), ''),
		        coalesce(r.requested_by, 0), coalesce(u.email, ''), r.reason, r.created_at
		   FROM replays r LEFT JOIN users u ON u.id = r.requested_by
		  WHERE r.event_id = $1 ORDER BY r.created_at DESC`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.Replay
	for rows.Next() {
		r := &domain.Replay{}
		if err := rows.Scan(&r.ID, &r.EventID, &r.DestinationID, &r.OriginalDelivery, &r.NewDelivery, &r.RequestedBy,
			&r.RequestedByEmail, &r.Reason, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ReplayByID loads a replay with its requester.
func (s *Store) ReplayInfo(ctx context.Context, replayID int64) (*domain.Replay, error) {
	r := &domain.Replay{}
	err := s.pool.QueryRow(ctx,
		`SELECT r.id, r.event_id, r.destination_id, coalesce(r.original_delivery_id, ''), coalesce(r.requested_by, 0),
		        coalesce(u.email, ''), r.reason, r.created_at
		   FROM replays r LEFT JOIN users u ON u.id = r.requested_by WHERE r.id = $1`, replayID).
		Scan(&r.ID, &r.EventID, &r.DestinationID, &r.OriginalDelivery, &r.RequestedBy, &r.RequestedByEmail, &r.Reason, &r.CreatedAt)
	return r, mapErr(err)
}
