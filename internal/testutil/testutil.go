// Package testutil provides isolated PostgreSQL schemas and fully wired
// application instances for integration and end-to-end tests.
//
// Tests that need a database read HOOKRELAY_TEST_DATABASE_URL. When it is
// unset they are skipped locally, but fail in CI (CI=true) so coverage can
// never silently disappear.
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/app"
	"github.com/vikramrao1994/hookrelay/internal/config"
	"github.com/vikramrao1994/hookrelay/internal/platform/password"
	"github.com/vikramrao1994/hookrelay/internal/store"
)

// DatabaseURL returns the test database URL or skips the test.
func DatabaseURL(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv("HOOKRELAY_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("HOOKRELAY_TEST_DATABASE_URL must be set in CI")
		}
		t.Skip("HOOKRELAY_TEST_DATABASE_URL not set; skipping database test (run `make test-db`)")
	}
	return dsn
}

// Schema creates a fresh schema, dropped when the test ends, and returns the
// DSN and search path to use.
func Schema(t testing.TB) (dsn, searchPath string) {
	t.Helper()
	dsn = DatabaseURL(t)
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	searchPath = "t_" + hex.EncodeToString(b)
	ctx := context.Background()
	admin, err := store.Open(ctx, dsn, store.Options{MaxConns: 2})
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	if err := admin.Exec(ctx, "CREATE SCHEMA "+searchPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = admin.Exec(context.Background(), "DROP SCHEMA "+searchPath+" CASCADE")
		admin.Close()
	})
	return dsn, searchPath
}

// Store returns a migrated store in an isolated schema.
func Store(t testing.TB) *store.Store {
	t.Helper()
	dsn, sp := Schema(t)
	st, err := store.Open(context.Background(), dsn, store.Options{MaxConns: 10, SearchPath: sp})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	return st
}

// Key is a fixed 32-byte test encryption key.
var Key = []byte("0123456789abcdef0123456789abcdef")

// Config returns a configuration suitable for tests: development mode,
// loopback destinations allowed, fast polling.
func Config(t testing.TB, dsn string) *config.Config {
	t.Helper()
	base, _ := url.Parse("http://hookrelay.test")
	return &config.Config{
		Env: "development", HTTPAddr: "127.0.0.1:0", BaseURL: base, DatabaseURL: dsn, DBMaxConns: 10,
		AutoMigrate: true, EncryptionKeys: [][]byte{Key}, SessionTTL: time.Hour, SessionIdle: time.Hour,
		Workers: 4, PollInterval: 100 * time.Millisecond, MaxBodyBytes: 64 << 10, MaxResponseBytes: 64 << 10,
		RetentionDays: 30, SigTolerance: 5 * time.Minute, IngestRate: 1000, IngestBurst: 1000,
		APIRate: 1000, APIBurst: 1000, LoginRate: 1000, LoginBurst: 1000,
		SSRFAllow: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")},
		LogLevel:  slog.LevelError, LogFormat: "text", ShutdownTimeout: 5 * time.Second,
	}
}

// App builds a fully wired application in an isolated schema. mutate may
// adjust the configuration first. Background work is not started.
func App(t testing.TB, mutate func(*config.Config)) *app.App {
	t.Helper()
	dsn, sp := Schema(t)
	cfg := Config(t, dsn)
	if mutate != nil {
		mutate(cfg)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		log = app.NewLogger(cfg, os.Stderr)
	}
	a, err := app.New(context.Background(), cfg, log, app.Options{
		SearchPath: sp, PasswordParams: password.Fast, Rand: func() float64 { return 0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	return a
}

// Eventually polls cond until it returns true or the timeout expires.
func Eventually(t testing.TB, timeout time.Duration, msg string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for: %s", timeout, msg)
}
