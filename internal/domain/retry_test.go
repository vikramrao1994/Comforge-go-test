package domain

import (
	"errors"
	"testing"
	"time"
)

func TestBackoffIsExponentialCappedAndJittered(t *testing.T) {
	p := RetryPolicy{MaxAttempts: 10, InitialBackoff: 10 * time.Second, MaxBackoff: time.Minute}
	low := func() float64 { return 0 }
	high := func() float64 { return 0.999999 }
	cases := []struct {
		next     int
		min, max time.Duration
	}{
		{2, 5 * time.Second, 10 * time.Second},  // initial
		{3, 10 * time.Second, 20 * time.Second}, // doubled
		{4, 20 * time.Second, 40 * time.Second},
		{5, 30 * time.Second, time.Minute}, // capped at MaxBackoff
		{9, 30 * time.Second, time.Minute},
	}
	for _, c := range cases {
		if got := p.Backoff(c.next, low); got != c.min {
			t.Errorf("Backoff(%d, low) = %s, want %s", c.next, got, c.min)
		}
		if got := p.Backoff(c.next, high); got < c.max-time.Millisecond || got > c.max {
			t.Errorf("Backoff(%d, high) = %s, want ≈%s", c.next, got, c.max)
		}
	}
	if got := p.Backoff(1, low); got != 0 {
		t.Errorf("first attempt must not wait, got %s", got)
	}
	// Very large attempt numbers must not overflow.
	if got := p.Backoff(1000, high); got > time.Minute {
		t.Errorf("Backoff(1000) = %s exceeds cap", got)
	}
}

func TestOutcomeRetryable(t *testing.T) {
	cases := []struct {
		o         Outcome
		success   bool
		retryable bool
	}{
		{Outcome{StatusCode: 200}, true, false},
		{Outcome{StatusCode: 204}, true, false},
		{Outcome{StatusCode: 301}, false, false}, // redirects are not followed
		{Outcome{StatusCode: 400}, false, false},
		{Outcome{StatusCode: 401}, false, false},
		{Outcome{StatusCode: 404}, false, false},
		{Outcome{StatusCode: 408}, false, true},
		{Outcome{StatusCode: 425}, false, true},
		{Outcome{StatusCode: 429}, false, true},
		{Outcome{StatusCode: 500}, false, true},
		{Outcome{StatusCode: 503}, false, true},
		{Outcome{Err: errors.New("connection refused")}, false, true},
	}
	for _, c := range cases {
		if c.o.Success() != c.success || c.o.Retryable() != c.retryable {
			t.Errorf("%+v: success=%v retryable=%v, want %v %v", c.o, c.o.Success(), c.o.Retryable(), c.success, c.retryable)
		}
	}
}

func TestNextStateTransitions(t *testing.T) {
	p := RetryPolicy{MaxAttempts: 3, InitialBackoff: 10 * time.Second, MaxBackoff: time.Hour}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	zero := func() float64 { return 0 }

	if tr := NextState(p, 3, 1, Outcome{StatusCode: 200}, now, zero); tr.Status != StatusSucceeded || tr.NextAttemptAt != nil {
		t.Errorf("2xx: got %+v", tr)
	}
	tr := NextState(p, 3, 1, Outcome{StatusCode: 503}, now, zero)
	if tr.Status != StatusRetrying || tr.NextAttemptAt == nil || !tr.NextAttemptAt.Equal(now.Add(5*time.Second)) {
		t.Errorf("first retryable failure: got %+v", tr)
	}
	if tr := NextState(p, 3, 3, Outcome{StatusCode: 503}, now, zero); tr.Status != StatusFailed {
		t.Errorf("exhausted attempts must fail, got %+v", tr)
	}
	if tr := NextState(p, 3, 1, Outcome{StatusCode: 422}, now, zero); tr.Status != StatusFailed {
		t.Errorf("non-retryable 4xx must fail immediately, got %+v", tr)
	}
	// Retry-After longer than the computed backoff wins, but is capped.
	tr = NextState(p, 3, 1, Outcome{StatusCode: 429, RetryAfter: 2 * time.Minute}, now, zero)
	if !tr.NextAttemptAt.Equal(now.Add(2 * time.Minute)) {
		t.Errorf("Retry-After not honoured: %+v", tr)
	}
	tr = NextState(p, 3, 1, Outcome{StatusCode: 429, RetryAfter: 48 * time.Hour}, now, zero)
	if !tr.NextAttemptAt.Equal(now.Add(time.Hour)) {
		t.Errorf("Retry-After not capped by MaxBackoff: %+v", tr)
	}
}

func TestRetryPolicyValidate(t *testing.T) {
	if err := DefaultRetryPolicy.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []RetryPolicy{
		{MaxAttempts: 0, InitialBackoff: time.Second, MaxBackoff: time.Second},
		{MaxAttempts: 51, InitialBackoff: time.Second, MaxBackoff: time.Second},
		{MaxAttempts: 3, InitialBackoff: 0, MaxBackoff: time.Second},
		{MaxAttempts: 3, InitialBackoff: time.Minute, MaxBackoff: time.Second},
	}
	for _, p := range bad {
		if p.Validate() == nil {
			t.Errorf("%+v should be invalid", p)
		}
	}
}
