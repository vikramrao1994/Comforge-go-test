// Package store is HookRelay's PostgreSQL persistence layer. It is the only
// package that talks to the database; all queries are parameterized.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/vikramrao1994/hookrelay/internal/domain"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// Store wraps a connection pool.
type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// Options tune the pool.
type Options struct {
	MaxConns int32
	// SearchPath, when set, is applied to every connection (used by tests to
	// isolate schemas).
	SearchPath string
}

// Open connects to PostgreSQL and verifies connectivity.
func Open(ctx context.Context, dsn string, opt Options) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if opt.MaxConns > 0 {
		cfg.MaxConns = opt.MaxConns
	}
	cfg.MinConns = 1
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.MaxConnLifetime = time.Hour
	cfg.HealthCheckPeriod = 30 * time.Second
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["application_name"] = "hookrelay"
	if opt.SearchPath != "" {
		cfg.ConnConfig.RuntimeParams["search_path"] = opt.SearchPath
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return &Store{pool: pool, now: time.Now}, nil
}

// Close releases all connections.
func (s *Store) Close() { s.pool.Close() }

// Ping checks database connectivity.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// PoolStats reports connection pool usage.
func (s *Store) PoolStats() (total, idle, max int32) {
	st := s.pool.Stat()
	return st.TotalConns(), st.IdleConns(), st.MaxConns()
}

// Exec runs a statement (used by tests and tooling).
func (s *Store) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := s.pool.Exec(ctx, sql, args...)
	return err
}

type migration struct {
	version int
	name    string
	sql     string
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		name := e.Name()
		num, _, ok := strings.Cut(name, "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil || !strings.HasSuffix(name, ".sql") {
			return nil, fmt.Errorf("invalid migration file name %q", name)
		}
		b, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: name, sql: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i := range out {
		if out[i].version != i+1 {
			return nil, fmt.Errorf("migration versions must be contiguous from 1; found %s", out[i].name)
		}
	}
	return out, nil
}

// migrationLockID is an arbitrary constant for pg_advisory_lock.
const migrationLockID = 727_215_001

// Migrate applies pending migrations inside transactions. A session-level
// advisory lock serializes concurrent starters.
func (s *Store) Migrate(ctx context.Context, log *slog.Logger) error {
	migs, err := loadMigrations()
	if err != nil {
		return err
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", migrationLockID); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", migrationLockID) //nolint:errcheck

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version integer PRIMARY KEY, name text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	var current int
	if err := conn.QueryRow(ctx, "SELECT coalesce(max(version), 0) FROM schema_migrations").Scan(&current); err != nil {
		return err
	}
	if current > len(migs) {
		return fmt.Errorf("database schema version %d is newer than this binary (%d); upgrade HookRelay", current, len(migs))
	}
	for _, m := range migs[current:] {
		start := time.Now()
		err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, m.sql); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "INSERT INTO schema_migrations (version, name) VALUES ($1, $2)", m.version, m.name)
			return err
		})
		if err != nil {
			return fmt.Errorf("apply migration %s: %w", m.name, err)
		}
		if log != nil {
			log.Info("applied migration", "migration", m.name, "duration_ms", time.Since(start).Milliseconds())
		}
	}
	return nil
}

// SchemaUpToDate reports whether all embedded migrations are applied.
func (s *Store) SchemaUpToDate(ctx context.Context) (bool, error) {
	migs, err := loadMigrations()
	if err != nil {
		return false, err
	}
	var current int
	err = s.pool.QueryRow(ctx, "SELECT coalesce(max(version), 0) FROM schema_migrations").Scan(&current)
	if err != nil {
		return false, err
	}
	return current == len(migs), nil
}

// tx runs fn in a transaction.
func (s *Store) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, fn)
}

// mapErr converts driver errors into domain errors.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23505": // unique_violation
			return fmt.Errorf("%w: %s", domain.ErrConflict, uniqueMessage(pg.ConstraintName))
		case "23503": // foreign_key_violation
			return domain.ErrNotFound
		}
	}
	return err
}

func uniqueMessage(constraint string) string {
	switch constraint {
	case "users_email_key":
		return "a user with this email already exists"
	case "sources_name_key":
		return "a source with this name already exists"
	case "destinations_name_key":
		return "a destination with this name already exists"
	}
	return "already exists"
}

// Page selects a slice of a result set.
type Page struct {
	Limit  int
	Offset int
}

// Normalize applies bounds.
func (p Page) Normalize() Page {
	if p.Limit <= 0 {
		p.Limit = 50
	}
	if p.Limit > 500 {
		p.Limit = 500
	}
	if p.Offset < 0 {
		p.Offset = 0
	}
	return p
}

// args accumulates positional query parameters.
type args []any

func (a *args) add(v any) string {
	*a = append(*a, v)
	return "$" + strconv.Itoa(len(*a))
}
