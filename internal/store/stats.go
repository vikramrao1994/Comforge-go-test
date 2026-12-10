package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Overview holds dashboard headline numbers for a time window.
type Overview struct {
	Events        int
	Succeeded     int
	Failed        int
	Pending       int // current: pending + retrying + processing
	Retrying      int // current
	AvgDurationMS float64
}

// SuccessRate returns succeeded / completed in the window, or -1.
func (o Overview) SuccessRate() float64 {
	if o.Succeeded+o.Failed == 0 {
		return -1
	}
	return float64(o.Succeeded) / float64(o.Succeeded+o.Failed)
}

// Overview computes headline numbers since `since`.
func (s *Store) Overview(ctx context.Context, since time.Time) (*Overview, error) {
	o := &Overview{}
	err := s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM events WHERE received_at >= $1),
		(SELECT count(*) FROM deliveries WHERE status = 'succeeded' AND completed_at >= $1),
		(SELECT count(*) FROM deliveries WHERE status = 'failed' AND completed_at >= $1),
		(SELECT count(*) FROM deliveries WHERE status IN ('pending', 'retrying', 'processing')),
		(SELECT count(*) FROM deliveries WHERE status = 'retrying'),
		(SELECT coalesce(avg(duration_ms), 0) FROM delivery_attempts WHERE started_at >= $1 AND status_code IS NOT NULL)`,
		since).Scan(&o.Events, &o.Succeeded, &o.Failed, &o.Pending, &o.Retrying, &o.AvgDurationMS)
	return o, err
}

// ActivityBucket is one bar of the activity chart.
type ActivityBucket struct {
	Start     time.Time
	Events    int
	Succeeded int
	Failed    int
}

// Activity returns per-bucket counts between since and now.
func (s *Store) Activity(ctx context.Context, since time.Time, bucket time.Duration) ([]ActivityBucket, error) {
	rows, err := s.pool.Query(ctx, `
		WITH buckets AS (
			SELECT generate_series(date_bin(make_interval(secs => $2), $1::timestamptz, 'epoch'),
			                       now(), make_interval(secs => $2)) AS start
		)
		SELECT b.start,
		       (SELECT count(*) FROM events e WHERE e.received_at >= b.start AND e.received_at < b.start + make_interval(secs => $2)),
		       (SELECT count(*) FROM deliveries d WHERE d.status = 'succeeded' AND d.completed_at >= b.start AND d.completed_at < b.start + make_interval(secs => $2)),
		       (SELECT count(*) FROM deliveries d WHERE d.status = 'failed' AND d.completed_at >= b.start AND d.completed_at < b.start + make_interval(secs => $2))
		  FROM buckets b ORDER BY b.start`, since, bucket.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ActivityBucket, error) {
		var b ActivityBucket
		return b, r.Scan(&b.Start, &b.Events, &b.Succeeded, &b.Failed)
	})
}

// QueueDepth returns current counts of non-terminal deliveries by status.
func (s *Store) QueueDepth(ctx context.Context) (map[string]float64, error) {
	out := map[string]float64{"pending": 0, "retrying": 0, "processing": 0}
	rows, err := s.pool.Query(ctx,
		`SELECT status, count(*) FROM deliveries WHERE status IN ('pending', 'retrying', 'processing') GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		var n int64
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = float64(n)
	}
	return out, rows.Err()
}

// OldestDueAge returns the age in seconds of the oldest due delivery (0 when
// the queue is empty). A growing value means workers are falling behind.
func (s *Store) OldestDueAge(ctx context.Context) (float64, error) {
	var age float64
	err := s.pool.QueryRow(ctx,
		`SELECT coalesce(extract(epoch FROM now() - min(next_attempt_at)), 0) FROM deliveries
		  WHERE status IN ('pending', 'retrying') AND next_attempt_at <= now()`).Scan(&age)
	return age, err
}

// PurgeEvents deletes up to batch events received before cutoff whose
// deliveries are all terminal. Deliveries and attempts cascade.
func (s *Store) PurgeEvents(ctx context.Context, cutoff time.Time, batch int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM events WHERE id IN (
			SELECT e.id FROM events e
			 WHERE e.received_at < $1
			   AND NOT EXISTS (SELECT 1 FROM deliveries d WHERE d.event_id = e.id AND d.status IN ('pending', 'retrying', 'processing'))
			 ORDER BY e.received_at LIMIT $2)`, cutoff, batch)
	return tag.RowsAffected(), err
}
