package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/vikramrao1994/hookrelay/internal/domain"
)

// NotifyChannel is the LISTEN/NOTIFY channel that wakes delivery workers.
const NotifyChannel = "hookrelay_deliveries"

// IngestResult describes the outcome of persisting an event.
type IngestResult struct {
	EventID    string
	Duplicate  bool
	Deliveries int
}

// InsertEvent persists an event and schedules one delivery per enabled,
// linked destination in a single transaction. When the idempotency key was
// already used for this source, nothing is written and the original event id
// is returned with Duplicate set.
func (s *Store) InsertEvent(ctx context.Context, ev *domain.Event) (*IngestResult, error) {
	res := &IngestResult{}
	headers, err := json.Marshal(ev.Headers)
	if err != nil {
		return nil, err
	}
	var key any
	if ev.IdempotencyKey != "" {
		key = ev.IdempotencyKey
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var receivedAt time.Time
		err := tx.QueryRow(ctx,
			`INSERT INTO events (id, source_id, idempotency_key, method, content_type, headers, body, body_size, remote_addr)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			 ON CONFLICT (source_id, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
			 RETURNING received_at`,
			ev.ID, ev.SourceID, key, ev.Method, ev.ContentType, headers, ev.Body, len(ev.Body), ev.RemoteAddr).Scan(&receivedAt)
		if err == pgx.ErrNoRows {
			res.Duplicate = true
			return tx.QueryRow(ctx,
				`SELECT e.id, (SELECT count(*) FROM deliveries d WHERE d.event_id = e.id AND d.replay_id IS NULL)
				   FROM events e WHERE e.source_id = $1 AND e.idempotency_key = $2`,
				ev.SourceID, ev.IdempotencyKey).Scan(&res.EventID, &res.Deliveries)
		}
		if err != nil {
			return err
		}
		ev.ReceivedAt = receivedAt
		res.EventID = ev.ID

		rows, err := tx.Query(ctx,
			`SELECT d.id, d.max_attempts FROM source_destinations sd JOIN destinations d ON d.id = sd.destination_id
			  WHERE sd.source_id = $1 AND d.enabled ORDER BY d.id`, ev.SourceID)
		if err != nil {
			return err
		}
		type target struct {
			id  int64
			max int
		}
		targets, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (target, error) {
			var t target
			return t, r.Scan(&t.id, &t.max)
		})
		if err != nil {
			return err
		}
		if len(targets) == 0 {
			return nil
		}
		ids := make([]string, len(targets))
		dests := make([]int64, len(targets))
		maxes := make([]int32, len(targets))
		for i, t := range targets {
			ids[i] = domain.NewID("dlv", receivedAt)
			dests[i], maxes[i] = t.id, int32(t.max)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO deliveries (id, event_id, destination_id, status, max_attempts, next_attempt_at)
			 SELECT unnest($1::text[]), $2, unnest($3::bigint[]), 'pending', unnest($4::int[]), now()`,
			ids, ev.ID, dests, maxes); err != nil {
			return err
		}
		res.Deliveries = len(targets)
		// Delivered to listeners only if the transaction commits.
		_, err = tx.Exec(ctx, `SELECT pg_notify($1, '')`, NotifyChannel)
		return err
	})
	if err != nil {
		return nil, mapErr(err)
	}
	return res, nil
}

// EventFilter narrows event listings.
type EventFilter struct {
	SourceID      int64
	DestinationID int64
	Status        domain.DeliveryStatus // events with at least one delivery in this status
	From, To      *time.Time
	Query         string // event id, idempotency key, or payload substring
}

func (f EventFilter) where(a *args) string {
	var conds []string
	if f.SourceID > 0 {
		conds = append(conds, "e.source_id = "+a.add(f.SourceID))
	}
	if f.DestinationID > 0 || f.Status != "" {
		c := "EXISTS (SELECT 1 FROM deliveries x WHERE x.event_id = e.id"
		if f.DestinationID > 0 {
			c += " AND x.destination_id = " + a.add(f.DestinationID)
		}
		if f.Status != "" {
			c += " AND x.status = " + a.add(string(f.Status))
		}
		conds = append(conds, c+")")
	}
	if f.From != nil {
		conds = append(conds, "e.received_at >= "+a.add(*f.From))
	}
	if f.To != nil {
		conds = append(conds, "e.received_at < "+a.add(*f.To))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		if domain.ValidID("evt", q) {
			conds = append(conds, "e.id = "+a.add(q))
		} else {
			p := a.add(q)
			conds = append(conds, "(e.idempotency_key = "+p+" OR position("+a.add([]byte(q))+"::bytea IN e.body) > 0)")
		}
	}
	if len(conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(conds, " AND ")
}

const eventListCols = `e.id, e.source_id, s.name, coalesce(e.idempotency_key, ''), e.method, e.content_type, e.body_size,
	e.remote_addr, e.received_at,
	(SELECT count(*) FROM deliveries d WHERE d.event_id = e.id),
	(SELECT count(*) FROM deliveries d WHERE d.event_id = e.id AND d.status = 'failed')`

func scanEventRow(row pgx.Row, extra ...any) (*domain.Event, error) {
	ev := &domain.Event{}
	dest := []any{&ev.ID, &ev.SourceID, &ev.SourceName, &ev.IdempotencyKey, &ev.Method, &ev.ContentType, &ev.BodySize,
		&ev.RemoteAddr, &ev.ReceivedAt, &ev.DeliveryCount, &ev.FailedCount}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return nil, mapErr(err)
	}
	return ev, nil
}

// ListEvents returns a page of events, newest first. hasMore reports whether
// another page exists.
func (s *Store) ListEvents(ctx context.Context, f EventFilter, p Page) (out []*domain.Event, hasMore bool, err error) {
	p = p.Normalize()
	var a args
	where := f.where(&a)
	rows, err := s.pool.Query(ctx, `SELECT `+eventListCols+` FROM events e JOIN sources s ON s.id = e.source_id`+where+
		` ORDER BY e.received_at DESC, e.id DESC LIMIT `+a.add(p.Limit+1)+` OFFSET `+a.add(p.Offset), a...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		ev, err := scanEventRow(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, ev)
	}
	if len(out) > p.Limit {
		return out[:p.Limit], true, rows.Err()
	}
	return out, false, rows.Err()
}

// EventByID loads an event including headers and body.
func (s *Store) EventByID(ctx context.Context, id string) (*domain.Event, error) {
	var headers []byte
	var body []byte
	ev, err := scanEventRow(s.pool.QueryRow(ctx,
		`SELECT `+eventListCols+`, e.headers, e.body FROM events e JOIN sources s ON s.id = e.source_id WHERE e.id = $1`, id),
		&headers, &body)
	if err != nil {
		return nil, err
	}
	ev.Body = body
	if err := json.Unmarshal(headers, &ev.Headers); err != nil {
		return nil, err
	}
	return ev, nil
}

// Listen blocks, calling onNotify for every notification on NotifyChannel,
// until ctx is cancelled or the connection fails (the error is returned so
// the caller can reconnect).
func (s *Store) Listen(ctx context.Context, onNotify func()) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer func() {
		// The connection is in LISTEN state; close it rather than return it to the pool.
		_ = conn.Conn().Close(context.WithoutCancel(ctx))
		conn.Release()
	}()
	if _, err := conn.Exec(ctx, "LISTEN "+NotifyChannel); err != nil {
		return err
	}
	onNotify() // catch anything queued while we were not listening
	for {
		if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
			return err
		}
		onNotify()
	}
}
