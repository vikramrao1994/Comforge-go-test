package config

import (
	"strings"
	"testing"
)

func env(m map[string]string) Getenv { return func(k string) string { return m[k] } }

func TestDefaultsAreSecure(t *testing.T) {
	c, err := LoadFrom(env(map[string]string{
		"HOOKRELAY_DATABASE_URL":    "postgres://x",
		"HOOKRELAY_ENCRYPTION_KEYS": "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Env != "production" || len(c.SSRFAllow) != 0 || c.Development() {
		t.Errorf("production defaults weakened: env=%s ssrf=%v", c.Env, c.SSRFAllow)
	}
	if c.MaxBodyBytes != 1<<20 || c.Workers != 8 || c.RetentionDays != 30 {
		t.Errorf("unexpected defaults: %+v", c)
	}
	c2, _ := LoadFrom(env(map[string]string{
		"HOOKRELAY_DATABASE_URL": "postgres://x", "HOOKRELAY_ENCRYPTION_KEYS": "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=",
		"HOOKRELAY_BASE_URL": "https://hooks.example.com",
	}))
	if !c2.CookieSecure {
		t.Error("cookies must be Secure when BASE_URL is https")
	}
}

func TestInvalidConfigurationIsReported(t *testing.T) {
	_, err := LoadFrom(env(map[string]string{
		"HOOKRELAY_ENCRYPTION_KEYS":  "dG9vc2hvcnQ=",
		"HOOKRELAY_WORKERS":          "0",
		"HOOKRELAY_SSRF_ALLOW_CIDRS": "not-a-cidr",
		"HOOKRELAY_ADMIN_EMAIL":      "a@b.c",
	}))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"DATABASE_URL", "ENCRYPTION_KEYS", "WORKERS", "SSRF_ALLOW_CIDRS", "ADMIN_PASSWORD"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}
