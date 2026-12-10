// Package config loads HookRelay's configuration from environment variables.
// Every variable is prefixed with HOOKRELAY_; see docs/configuration.md.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/platform/secretbox"
	"github.com/vikramrao1994/hookrelay/internal/platform/ssrf"
)

// Config is the complete runtime configuration.
type Config struct {
	Env              string // "production" or "development"
	HTTPAddr         string
	BaseURL          *url.URL
	DatabaseURL      string
	DBMaxConns       int32
	AutoMigrate      bool
	EncryptionKeys   [][]byte
	CookieSecure     bool
	SessionTTL       time.Duration
	SessionIdle      time.Duration
	Workers          int
	PollInterval     time.Duration
	MaxBodyBytes     int64
	MaxResponseBytes int64
	RetentionDays    int
	SigTolerance     time.Duration
	IngestRate       float64
	IngestBurst      int
	APIRate          float64
	APIBurst         int
	LoginRate        float64
	LoginBurst       int
	SSRFAllow        []netip.Prefix
	TrustedProxies   []netip.Prefix
	LogLevel         slog.Level
	LogFormat        string
	MetricsToken     string
	AdminEmail       string
	AdminPassword    string
	ShutdownTimeout  time.Duration
}

// Development reports whether development mode is enabled.
func (c *Config) Development() bool { return c.Env == "development" }

// Getenv abstracts os.Getenv for tests.
type Getenv func(string) string

// Load reads configuration from the process environment.
func Load() (*Config, error) { return LoadFrom(os.Getenv) }

// LoadFrom reads configuration using get.
func LoadFrom(get Getenv) (*Config, error) {
	p := parser{get: get}
	c := &Config{
		Env:              p.str("ENV", "production"),
		HTTPAddr:         p.str("HTTP_ADDR", ":8080"),
		DatabaseURL:      p.str("DATABASE_URL", ""),
		DBMaxConns:       int32(p.int("DB_MAX_CONNS", 20, 2, 500)),
		AutoMigrate:      p.bool("AUTO_MIGRATE", true),
		SessionTTL:       p.dur("SESSION_TTL", 24*time.Hour),
		SessionIdle:      p.dur("SESSION_IDLE_TIMEOUT", 2*time.Hour),
		Workers:          p.int("WORKERS", 8, 1, 256),
		PollInterval:     p.dur("POLL_INTERVAL", time.Second),
		MaxBodyBytes:     int64(p.int("MAX_BODY_BYTES", 1<<20, 1024, 64<<20)),
		MaxResponseBytes: int64(p.int("MAX_RESPONSE_BYTES", 64<<10, 1024, 10<<20)),
		RetentionDays:    p.int("RETENTION_DAYS", 30, 0, 3650),
		SigTolerance:     p.dur("SIGNATURE_TOLERANCE", 5*time.Minute),
		IngestRate:       p.float("RATE_LIMIT_INGEST_RPS", 50),
		IngestBurst:      p.int("RATE_LIMIT_INGEST_BURST", 100, 1, 1_000_000),
		APIRate:          p.float("RATE_LIMIT_API_RPS", 20),
		APIBurst:         p.int("RATE_LIMIT_API_BURST", 60, 1, 1_000_000),
		LoginRate:        p.float("RATE_LIMIT_LOGIN_RPS", 0.1),
		LoginBurst:       p.int("RATE_LIMIT_LOGIN_BURST", 5, 1, 1000),
		LogFormat:        p.str("LOG_FORMAT", "json"),
		MetricsToken:     p.str("METRICS_TOKEN", ""),
		AdminEmail:       p.str("ADMIN_EMAIL", ""),
		AdminPassword:    p.str("ADMIN_PASSWORD", ""),
		ShutdownTimeout:  p.dur("SHUTDOWN_TIMEOUT", 30*time.Second),
	}
	if c.Env != "production" && c.Env != "development" {
		p.fail("ENV", "must be production or development")
	}
	base := p.str("BASE_URL", "http://localhost:8080")
	if u, err := url.Parse(strings.TrimRight(base, "/")); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		p.fail("BASE_URL", "must be an absolute http(s) URL")
	} else {
		c.BaseURL = u
	}
	c.CookieSecure = p.bool("COOKIE_SECURE", c.BaseURL != nil && c.BaseURL.Scheme == "https")
	if c.DatabaseURL == "" {
		p.fail("DATABASE_URL", "is required")
	}
	if keys, err := secretbox.ParseKeys(p.str("ENCRYPTION_KEYS", "")); err != nil {
		p.fail("ENCRYPTION_KEYS", err.Error())
	} else if len(keys) == 0 {
		p.fail("ENCRYPTION_KEYS", "is required (generate one with: openssl rand -base64 32)")
	} else {
		for _, k := range keys {
			if len(k) != 32 {
				p.fail("ENCRYPTION_KEYS", "each key must decode to 32 bytes")
				break
			}
		}
		c.EncryptionKeys = keys
	}
	var err error
	if c.SSRFAllow, err = ssrf.ParseCIDRs(p.str("SSRF_ALLOW_CIDRS", "")); err != nil {
		p.fail("SSRF_ALLOW_CIDRS", err.Error())
	}
	if c.TrustedProxies, err = ssrf.ParseCIDRs(p.str("TRUSTED_PROXIES", "")); err != nil {
		p.fail("TRUSTED_PROXIES", err.Error())
	}
	switch strings.ToLower(p.str("LOG_LEVEL", "info")) {
	case "debug":
		c.LogLevel = slog.LevelDebug
	case "info":
		c.LogLevel = slog.LevelInfo
	case "warn":
		c.LogLevel = slog.LevelWarn
	case "error":
		c.LogLevel = slog.LevelError
	default:
		p.fail("LOG_LEVEL", "must be debug, info, warn or error")
	}
	if c.LogFormat != "json" && c.LogFormat != "text" {
		p.fail("LOG_FORMAT", "must be json or text")
	}
	if c.PollInterval < 100*time.Millisecond {
		p.fail("POLL_INTERVAL", "must be at least 100ms")
	}
	if (c.AdminEmail == "") != (c.AdminPassword == "") {
		p.fail("ADMIN_EMAIL", "ADMIN_EMAIL and ADMIN_PASSWORD must be set together")
	}
	if len(p.errs) > 0 {
		return nil, errors.Join(p.errs...)
	}
	return c, nil
}

type parser struct {
	get  Getenv
	errs []error
}

func (p *parser) fail(key, msg string) {
	p.errs = append(p.errs, fmt.Errorf("HOOKRELAY_%s %s", key, msg))
}

func (p *parser) str(key, def string) string {
	if v := strings.TrimSpace(p.get("HOOKRELAY_" + key)); v != "" {
		return v
	}
	return def
}

func (p *parser) int(key string, def, lo, hi int) int {
	v := p.str(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		p.fail(key, fmt.Sprintf("must be an integer between %d and %d", lo, hi))
		return def
	}
	return n
}

func (p *parser) float(key string, def float64) float64 {
	v := p.str(key, "")
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 {
		p.fail(key, "must be a non-negative number (0 disables)")
		return def
	}
	return f
}

func (p *parser) bool(key string, def bool) bool {
	v := p.str(key, "")
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		p.fail(key, "must be true or false")
		return def
	}
	return b
}

func (p *parser) dur(key string, def time.Duration) time.Duration {
	v := p.str(key, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		p.fail(key, "must be a positive duration such as 30s or 5m")
		return def
	}
	return d
}
