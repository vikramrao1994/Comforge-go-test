// Package app wires HookRelay together: configuration, database, services,
// the delivery engine and the HTTP server. It is the composition root used by
// cmd/hookrelay and by end-to-end tests.
package app

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/config"
	"github.com/vikramrao1994/hookrelay/internal/delivery"
	"github.com/vikramrao1994/hookrelay/internal/http/api"
	"github.com/vikramrao1994/hookrelay/internal/http/httpx"
	"github.com/vikramrao1994/hookrelay/internal/http/ingest"
	"github.com/vikramrao1994/hookrelay/internal/http/web"
	"github.com/vikramrao1994/hookrelay/internal/platform/metrics"
	"github.com/vikramrao1994/hookrelay/internal/platform/outbound"
	"github.com/vikramrao1994/hookrelay/internal/platform/password"
	"github.com/vikramrao1994/hookrelay/internal/platform/ratelimit"
	"github.com/vikramrao1994/hookrelay/internal/platform/redact"
	"github.com/vikramrao1994/hookrelay/internal/platform/secretbox"
	"github.com/vikramrao1994/hookrelay/internal/platform/ssrf"
	"github.com/vikramrao1994/hookrelay/internal/service"
	"github.com/vikramrao1994/hookrelay/internal/store"
)

// Version is set at build time with -ldflags "-X .../internal/app.Version=…".
var Version = "dev"

// App is a fully wired HookRelay instance.
type App struct {
	Cfg     *config.Config
	Log     *slog.Logger
	Store   *store.Store
	Service *service.Service
	Engine  *delivery.Engine
	Handler http.Handler
	Metrics *metrics.Registry

	shuttingDown atomic.Bool
}

// Options adjust construction (mainly for tests).
type Options struct {
	SearchPath     string          // isolate a test schema
	PasswordParams password.Params // zero = production defaults
	Resolver       ssrf.Resolver
	Rand           func() float64
}

// NewLogger builds the structured logger with secret redaction.
func NewLogger(cfg *config.Config, w io.Writer) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel, ReplaceAttr: redact.ReplaceAttr}
	var h slog.Handler
	if cfg.LogFormat == "text" {
		h = slog.NewTextHandler(w, opts)
	} else {
		h = slog.NewJSONHandler(w, opts)
	}
	return slog.New(h).With("service", "hookrelay")
}

// New connects to the database and builds every component. It does not
// start background work; call Run or Start.
func New(ctx context.Context, cfg *config.Config, log *slog.Logger, opt Options) (*App, error) {
	st, err := store.Open(ctx, cfg.DatabaseURL, store.Options{MaxConns: cfg.DBMaxConns, SearchPath: opt.SearchPath})
	if err != nil {
		return nil, err
	}
	if cfg.AutoMigrate {
		if err := st.Migrate(ctx, log); err != nil {
			st.Close()
			return nil, err
		}
	}
	box, err := secretbox.New(cfg.EncryptionKeys...)
	if err != nil {
		st.Close()
		return nil, err
	}
	policy := ssrf.Policy{Allowed: cfg.SSRFAllow}
	sender := outbound.NewSender(policy, cfg.MaxResponseBytes)
	sender.UserAgent = "HookRelay/" + Version

	svc := service.New(st, box, sender, service.Options{
		BaseURL: cfg.BaseURL.String(), SigTolerance: cfg.SigTolerance, SessionTTL: cfg.SessionTTL,
		SessionIdle: cfg.SessionIdle, PasswordParams: opt.PasswordParams, SSRF: policy, Resolver: opt.Resolver,
		MaxBodyBytes: cfg.MaxBodyBytes,
	}, log)

	reg := metrics.NewRegistry()
	eng := delivery.New(st, box, sender, delivery.Config{
		Workers: cfg.Workers, PollInterval: cfg.PollInterval, RetentionDays: cfg.RetentionDays,
		SessionIdle: cfg.SessionIdle, Rand: opt.Rand,
	}, delivery.NewMetrics(reg), log)

	a := &App{Cfg: cfg, Log: log, Store: st, Service: svc, Engine: eng, Metrics: reg}
	if a.Handler, err = a.routes(); err != nil {
		st.Close()
		return nil, err
	}
	return a, nil
}

func routeGroup(r *http.Request) string {
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/in/"):
		return "ingest"
	case strings.HasPrefix(p, "/api/"):
		return "api"
	case strings.HasPrefix(p, "/static/"), p == "/favicon.ico":
		return "static"
	case p == "/healthz", p == "/readyz":
		return "health"
	case p == "/metrics":
		return "metrics"
	}
	return "dashboard"
}

func (a *App) routes() (http.Handler, error) {
	cfg := a.Cfg
	reqs := a.Metrics.NewCounter("hookrelay_http_requests_total", "HTTP requests by route group and status class.", "route", "code")
	lat := a.Metrics.NewHistogram("hookrelay_http_request_duration_seconds", "HTTP request latency by route group.", metrics.DefaultLatencyBuckets, "route")
	ingestReqs := a.Metrics.NewCounter("hookrelay_ingest_requests_total", "Webhook ingestion requests by result.", "result")
	a.Metrics.NewGaugeFunc("hookrelay_queue_depth", "Deliveries not yet completed, by status.", "status", a.Store.QueueDepth)
	a.Metrics.NewGaugeFunc("hookrelay_queue_oldest_due_seconds", "Age of the oldest delivery that is due but not yet claimed.", "", func(ctx context.Context) (map[string]float64, error) {
		v, err := a.Store.OldestDueAge(ctx)
		return map[string]float64{"": v}, err
	})
	a.Metrics.NewGaugeFunc("hookrelay_db_connections", "Database pool connections.", "state", func(context.Context) (map[string]float64, error) {
		total, idle, max := a.Store.PoolStats()
		return map[string]float64{"total": float64(total), "idle": float64(idle), "max": float64(max)}, nil
	})
	a.Metrics.NewGaugeFunc("hookrelay_workers", "Configured delivery workers.", "", func(context.Context) (map[string]float64, error) {
		return map[string]float64{"": float64(cfg.Workers)}, nil
	})
	build := a.Metrics.NewGauge("hookrelay_build_info", "Build information.", "version")
	build.Set(1, Version)

	mux := http.NewServeMux()
	ing := &ingest.Handler{Service: a.Service, MaxBody: cfg.MaxBodyBytes, Log: a.Log, Requests: ingestReqs,
		Limiter: ratelimit.New(cfg.IngestRate, cfg.IngestBurst), OnAccept: a.Engine.Wake}
	mux.Handle("/in/{token}", ing)

	apiLimiter := ratelimit.New(cfg.APIRate, cfg.APIBurst)
	limited := func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteProblem(w, r, http.StatusTooManyRequests, "rate limit exceeded")
	}
	apiMux := http.NewServeMux()
	(&api.API{Svc: a.Service, Log: a.Log, BaseURL: cfg.BaseURL, OnWork: a.Engine.Wake}).Routes(apiMux)
	mux.Handle("/api/v1/", httpx.RateLimit(apiLimiter, httpx.ByClientIP, limited)(maxBody(apiMux, 1<<20)))
	mux.HandleFunc("GET /api/openapi.yaml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		_, _ = w.Write(api.OpenAPISpec)
	})

	wb := &web.Web{Svc: a.Service, Log: a.Log, BaseURL: cfg.BaseURL, CookieSecure: cfg.CookieSecure,
		LoginLimiter: ratelimit.New(cfg.LoginRate, cfg.LoginBurst), OnWork: a.Engine.Wake, Info: a.systemInfo()}
	if err := wb.Init(); err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	webMux := http.NewServeMux()
	wb.Routes(webMux)
	mux.Handle("/", maxBody(webMux, 1<<20))

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": Version})
	})
	mux.HandleFunc("GET /readyz", a.readyz)
	mux.HandleFunc("GET /metrics", a.metrics)

	var h http.Handler = mux
	h = httpx.SecurityHeaders(cfg.BaseURL.Scheme == "https")(h)
	h = httpx.Observe(a.Log, cfg.TrustedProxies, reqs, lat, routeGroup)(h)
	return h, nil
}

func maxBody(next http.Handler, n int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, n)
		next.ServeHTTP(w, r)
	})
}

func (a *App) systemInfo() web.SystemInfo {
	cfg := a.Cfg
	allow := make([]string, len(cfg.SSRFAllow))
	for i, p := range cfg.SSRFAllow {
		allow[i] = p.String()
	}
	rate := "disabled"
	if cfg.IngestRate > 0 {
		rate = fmt.Sprintf("%g req/s per source (burst %d)", cfg.IngestRate, cfg.IngestBurst)
	}
	return web.SystemInfo{Version: Version, Env: cfg.Env, Workers: cfg.Workers, RetentionDays: cfg.RetentionDays,
		MaxBodyBytes: cfg.MaxBodyBytes, SigTolerance: cfg.SigTolerance, SSRFAllow: allow, IngestRateLimit: rate,
		DatabaseMaxConns: cfg.DBMaxConns}
}

// readyz reports whether this instance should receive traffic: the database
// is reachable, the schema is current, workers are polling, and shutdown has
// not begun.
func (a *App) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	checks := map[string]string{"database": "ok", "schema": "ok", "workers": "ok"}
	ok := true
	if err := a.Store.Ping(ctx); err != nil {
		checks["database"], ok = "unreachable", false
	} else if current, err := a.Store.SchemaUpToDate(ctx); err != nil || !current {
		checks["schema"], ok = "migrations pending", false
	}
	if !a.Engine.Healthy() {
		checks["workers"], ok = "not polling", false
	}
	if a.shuttingDown.Load() {
		checks["shutdown"], ok = "in progress", false
	}
	status := http.StatusOK
	state := "ready"
	if !ok {
		status, state = http.StatusServiceUnavailable, "not_ready"
	}
	httpx.WriteJSON(w, status, map[string]any{"status": state, "checks": checks})
}

func (a *App) metrics(w http.ResponseWriter, r *http.Request) {
	if tok := a.Cfg.MetricsToken; tok != "" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	a.Metrics.Write(ctx, w)
}

// Start begins background delivery work.
func (a *App) Start() { a.Engine.Start() }

// Run serves HTTP and runs workers until ctx is cancelled, then shuts down
// gracefully: readiness fails first, in-flight HTTP requests finish, the
// delivery engine drains, then the database pool closes.
func (a *App) Run(ctx context.Context) error {
	if a.Cfg.AdminEmail != "" {
		created, err := a.Service.BootstrapAdmin(ctx, a.Cfg.AdminEmail, a.Cfg.AdminPassword)
		if err != nil {
			return fmt.Errorf("bootstrap admin: %w", err)
		}
		if created {
			a.Log.Info("created initial admin user", "email", a.Cfg.AdminEmail)
		}
	}
	if n, err := a.Service.CountUsers(ctx); err == nil && n == 0 {
		a.Log.Warn("no users exist; create one with `hookrelay user create` or set HOOKRELAY_ADMIN_EMAIL and HOOKRELAY_ADMIN_PASSWORD")
	}
	if len(a.Cfg.SSRFAllow) > 0 {
		a.Log.Warn("SSRF protection exceptions are configured; destinations in these ranges are reachable",
			"cidrs", fmt.Sprint(a.Cfg.SSRFAllow), "env", a.Cfg.Env)
	}

	srv := &http.Server{
		Addr: a.Cfg.HTTPAddr, Handler: a.Handler,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 90 * time.Second,
		IdleTimeout: 120 * time.Second, MaxHeaderBytes: 64 << 10,
		ErrorLog: slog.NewLogLogger(a.Log.Handler(), slog.LevelWarn),
	}
	ln, err := net.Listen("tcp", a.Cfg.HTTPAddr)
	if err != nil {
		return err
	}
	a.Start()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	a.Log.Info("hookrelay started", "addr", ln.Addr().String(), "base_url", a.Cfg.BaseURL.String(), "version", Version, "env", a.Cfg.Env)

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			a.shutdown(srv)
			return err
		}
	case <-ctx.Done():
	}
	return a.shutdown(srv)
}

func (a *App) shutdown(srv *http.Server) error {
	a.shuttingDown.Store(true)
	a.Log.Info("shutting down", "timeout", a.Cfg.ShutdownTimeout)
	ctx, cancel := context.WithTimeout(context.Background(), a.Cfg.ShutdownTimeout)
	defer cancel()
	var errs []error
	if err := srv.Shutdown(ctx); err != nil {
		errs = append(errs, fmt.Errorf("http shutdown: %w", err))
	}
	if err := a.Engine.Shutdown(ctx); err != nil {
		errs = append(errs, fmt.Errorf("engine shutdown: %w", err))
	}
	a.Store.Close()
	a.Log.Info("shutdown complete")
	return errors.Join(errs...)
}

// Close releases resources without running the server (tests).
func (a *App) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = a.Engine.Shutdown(ctx)
	a.Store.Close()
}

// LogToStderr is a convenience for commands.
func LogToStderr(cfg *config.Config) *slog.Logger { return NewLogger(cfg, os.Stderr) }
