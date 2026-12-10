// Package delivery runs HookRelay's durable background work: delivery
// workers, recovery of interrupted deliveries, and data retention.
//
// See docs/decisions/0001-postgres-as-the-delivery-queue.md for the design.
package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/metrics"
	"github.com/vikramrao1994/hookrelay/internal/platform/outbound"
	"github.com/vikramrao1994/hookrelay/internal/platform/secretbox"
	"github.com/vikramrao1994/hookrelay/internal/service"
	"github.com/vikramrao1994/hookrelay/internal/store"
)

// Config tunes the engine.
type Config struct {
	Workers       int
	PollInterval  time.Duration
	LeaseGrace    time.Duration // added to the destination timeout to form the lease
	ReapInterval  time.Duration
	RetentionDays int // 0 disables purging
	SessionIdle   time.Duration
	Rand          func() float64 // jitter source (tests); nil = math/rand
}

// Metrics are the engine's instruments.
type Metrics struct {
	Deliveries *metrics.CounterVec   // outcome
	Attempts   *metrics.CounterVec   // result
	Latency    *metrics.HistogramVec // result
	Busy       *metrics.GaugeVec
	Recovered  *metrics.CounterVec
	Purged     *metrics.CounterVec
}

// NewMetrics registers engine metrics.
func NewMetrics(r *metrics.Registry) *Metrics {
	return &Metrics{
		Deliveries: r.NewCounter("hookrelay_deliveries_completed_total", "Deliveries that reached a state after an attempt.", "outcome"),
		Attempts:   r.NewCounter("hookrelay_delivery_attempts_total", "Outbound delivery attempts by result class.", "result"),
		Latency:    r.NewHistogram("hookrelay_delivery_attempt_duration_seconds", "Outbound delivery attempt latency.", metrics.DefaultLatencyBuckets, "result"),
		Busy:       r.NewGauge("hookrelay_workers_busy", "Delivery workers currently sending a request."),
		Recovered:  r.NewCounter("hookrelay_deliveries_recovered_total", "Deliveries requeued after their worker lease expired."),
		Purged:     r.NewCounter("hookrelay_events_purged_total", "Events deleted by retention."),
	}
}

// Engine coordinates workers.
type Engine struct {
	store  *store.Store
	box    *secretbox.Box
	sender *outbound.Sender
	cfg    Config
	log    *slog.Logger
	m      *Metrics
	id     string

	wake     chan struct{}
	stopping chan struct{} // closed: stop claiming new work
	workCtx  context.Context
	abort    context.CancelFunc // cancels in-flight requests
	wg       sync.WaitGroup
	started  atomic.Bool
	busy     atomic.Int64
	lastPoll atomic.Int64
}

// New builds an engine.
func New(st *store.Store, box *secretbox.Box, sender *outbound.Sender, cfg Config, m *Metrics, log *slog.Logger) *Engine {
	if cfg.Workers <= 0 {
		cfg.Workers = 4
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = time.Second
	}
	if cfg.LeaseGrace <= 0 {
		cfg.LeaseGrace = 30 * time.Second
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = 15 * time.Second
	}
	host, _ := os.Hostname()
	workCtx, abort := context.WithCancel(context.Background())
	return &Engine{
		store: st, box: box, sender: sender, cfg: cfg, log: log, m: m,
		id:   fmt.Sprintf("%s-%d-%s", host, os.Getpid(), domain.NewID("w", time.Now())[2:10]),
		wake: make(chan struct{}, 1), stopping: make(chan struct{}), workCtx: workCtx, abort: abort,
	}
}

// ID identifies this engine instance in leases and attempt records.
func (e *Engine) ID() string { return e.id }

// Busy returns the number of workers sending requests.
func (e *Engine) Busy() int64 { return e.busy.Load() }

// Healthy reports whether workers have polled recently.
func (e *Engine) Healthy() bool {
	if !e.started.Load() {
		return false
	}
	last := time.Unix(0, e.lastPoll.Load())
	return time.Since(last) < 10*e.cfg.PollInterval+30*time.Second
}

// Wake nudges an idle worker to poll immediately.
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Start launches workers and background loops. Call Shutdown to stop.
func (e *Engine) Start() {
	if !e.started.CompareAndSwap(false, true) {
		return
	}
	e.lastPoll.Store(time.Now().UnixNano())
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-e.stopping; cancel() }()

	e.goLoop(func() { e.listen(ctx) })
	e.goLoop(func() { e.every(ctx, e.cfg.ReapInterval, e.reap) })
	e.goLoop(func() { e.every(ctx, time.Hour, e.retention) })
	for i := 0; i < e.cfg.Workers; i++ {
		worker := fmt.Sprintf("%s/%d", e.id, i)
		e.goLoop(func() { e.work(worker) })
	}
	e.log.Info("delivery engine started", "engine", e.id, "workers", e.cfg.Workers)
}

func (e *Engine) goLoop(fn func()) {
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		fn()
	}()
}

// Shutdown stops claiming work and waits for in-flight deliveries. If ctx
// expires first, in-flight requests are cancelled; their attempts are
// recorded and the deliveries are requeued.
func (e *Engine) Shutdown(ctx context.Context) error {
	if !e.started.Load() {
		return nil
	}
	select {
	case <-e.stopping:
	default:
		close(e.stopping)
	}
	done := make(chan struct{})
	go func() { e.wg.Wait(); close(done) }()
	select {
	case <-done:
		e.abort()
		return nil
	case <-ctx.Done():
		e.log.Warn("shutdown deadline reached; cancelling in-flight deliveries", "in_flight", e.busy.Load())
		e.abort()
		<-done
		return ctx.Err()
	}
}

func (e *Engine) listen(ctx context.Context) {
	backoff := time.Second
	for {
		err := e.store.Listen(ctx, func() {
			// Wake every worker: one notification may cover several deliveries.
			for i := 0; i < e.cfg.Workers; i++ {
				e.Wake()
			}
		})
		if ctx.Err() != nil {
			return
		}
		e.log.Warn("delivery notification listener disconnected; relying on polling", "error", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (e *Engine) every(ctx context.Context, d time.Duration, fn func(context.Context)) {
	fn(ctx)
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn(ctx)
		}
	}
}

func (e *Engine) work(worker string) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-e.stopping:
			return
		default:
		}
		e.lastPoll.Store(time.Now().UnixNano())
		jobs, err := e.store.Claim(e.workCtx, worker, 1, e.cfg.LeaseGrace)
		if err != nil {
			if e.workCtx.Err() == nil {
				e.log.Error("claim deliveries failed", "worker", worker, "error", err)
			}
		}
		if len(jobs) > 0 {
			for _, j := range jobs {
				e.process(worker, j)
			}
			continue
		}
		// Idle: wait for a notification, the poll interval, or shutdown.
		// Jitter avoids synchronized polling across workers.
		timer.Reset(e.cfg.PollInterval + time.Duration(rand.Int64N(int64(e.cfg.PollInterval)/4+1)))
		select {
		case <-e.stopping:
			return
		case <-e.wake:
		case <-timer.C:
		}
	}
}

func (e *Engine) process(worker string, j *store.Job) {
	e.busy.Add(1)
	e.m.Busy.Add(1)
	defer func() {
		e.busy.Add(-1)
		e.m.Busy.Add(-1)
	}()
	log := e.log.With("delivery_id", j.DeliveryID, "event_id", j.EventID, "destination_id", j.DestinationID, "attempt", j.Attempt)

	req, err := service.BuildRequest(e.box, j.HeaderCipher, j.SecretCipher)
	started := time.Now()
	var resp *outbound.Response
	if err != nil {
		// Misconfiguration (e.g. encryption key removed): record a clear error.
		log.Error("cannot decrypt destination credentials", "error", err)
		resp = &outbound.Response{Err: err, ErrText: "cannot decrypt destination credentials; check HOOKRELAY_ENCRYPTION_KEYS"}
	} else {
		req.URL, req.ContentType, req.Body, req.Timeout = j.URL, j.ContentType, j.Body, j.Timeout
		req.EventID, req.DeliveryID, req.Attempt, req.Replay, req.Now = j.EventID, j.DeliveryID, j.Attempt, j.IsReplay, started
		resp = e.sender.Send(e.workCtx, req)
	}

	outcome := domain.Outcome{StatusCode: resp.StatusCode, Err: resp.Err, RetryAfter: resp.RetryAfter}
	tr := domain.NextState(j.Retry, j.MaxAttempts, j.Attempt, outcome, time.Now(), e.cfg.Rand)
	if errors.Is(resp.Err, context.Canceled) && e.workCtx.Err() != nil && tr.Status == domain.StatusRetrying {
		now := time.Now() // interrupted by shutdown: retry promptly after restart
		tr.NextAttemptAt = &now
	}
	errText := resp.ErrText
	if errText == "" && !outcome.Success() {
		errText = fmt.Sprintf("destination responded with HTTP %d", resp.StatusCode)
	}
	var code *int
	if resp.StatusCode != 0 {
		c := resp.StatusCode
		code = &c
	}
	result := &store.AttemptResult{
		Worker:     worker,
		Transition: tr,
		Attempt: domain.Attempt{
			DeliveryID: j.DeliveryID, Number: j.Attempt, StartedAt: started, DurationMS: int(resp.Duration.Milliseconds()),
			StatusCode: code, Error: errText, ResponseBody: resp.Body, ResponseHeader: resp.Headers,
			Retryable: outcome.Retryable(),
		},
	}
	// Record with a fresh context so shutdown cannot lose the result.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	held, err := e.store.Complete(ctx, result)
	switch {
	case err != nil:
		log.Error("recording delivery attempt failed; the lease will expire and the delivery will be retried", "error", err)
		return
	case !held:
		log.Warn("delivery lease lost before the result was recorded; another worker may retry it")
		return
	}

	class := resultClass(outcome)
	e.m.Attempts.Inc(class)
	e.m.Latency.Observe(resp.Duration.Seconds(), class)
	e.m.Deliveries.Inc(string(tr.Status))
	attrs := []any{"status", tr.Status, "http_status", resp.StatusCode, "duration_ms", resp.Duration.Milliseconds()}
	switch tr.Status {
	case domain.StatusSucceeded:
		log.Info("delivery succeeded", attrs...)
	case domain.StatusRetrying:
		log.Warn("delivery attempt failed; retry scheduled", append(attrs, "error", errText, "next_attempt_at", tr.NextAttemptAt)...)
	default:
		log.Error("delivery failed permanently", append(attrs, "error", errText)...)
	}
}

func resultClass(o domain.Outcome) string {
	switch {
	case o.Err != nil:
		return "network_error"
	case o.StatusCode >= 200 && o.StatusCode < 300:
		return "2xx"
	case o.StatusCode >= 300 && o.StatusCode < 400:
		return "3xx"
	case o.StatusCode >= 400 && o.StatusCode < 500:
		return "4xx"
	default:
		return "5xx"
	}
}

func (e *Engine) reap(ctx context.Context) {
	for {
		n, err := e.store.RecoverExpired(ctx, 100)
		if err != nil {
			if ctx.Err() == nil {
				e.log.Error("recovering expired deliveries failed", "error", err)
			}
			return
		}
		if n > 0 {
			e.m.Recovered.Add(float64(n))
			e.log.Warn("requeued deliveries whose worker stopped mid-attempt", "count", n)
		}
		if n < 100 {
			return
		}
	}
}

func (e *Engine) retention(ctx context.Context) {
	if e.cfg.SessionIdle > 0 {
		if _, err := e.store.DeleteExpiredSessions(ctx, e.cfg.SessionIdle); err != nil && ctx.Err() == nil {
			e.log.Error("deleting expired sessions failed", "error", err)
		}
	}
	if e.cfg.RetentionDays <= 0 {
		return
	}
	cutoff := time.Now().Add(-time.Duration(e.cfg.RetentionDays) * 24 * time.Hour)
	var total int64
	for ctx.Err() == nil {
		n, err := e.store.PurgeEvents(ctx, cutoff, 1000)
		if err != nil {
			if ctx.Err() == nil {
				e.log.Error("retention purge failed", "error", err)
			}
			break
		}
		total += n
		if n < 1000 {
			break
		}
	}
	if total > 0 {
		e.m.Purged.Add(float64(total))
		e.log.Info("retention purged old events", "count", total, "older_than_days", e.cfg.RetentionDays)
	}
}
