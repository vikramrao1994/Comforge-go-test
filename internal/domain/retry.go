package domain

import (
	"math/rand/v2"
	"net/http"
	"time"
)

// Backoff returns the delay before attempt number next (2 = first retry)
// using exponential backoff with "equal jitter": half the exponential delay
// is fixed, the other half is random. rnd returns a value in [0, 1); pass nil
// to use math/rand.
func (p RetryPolicy) Backoff(next int, rnd func() float64) time.Duration {
	if next < 2 {
		return 0
	}
	if rnd == nil {
		rnd = rand.Float64
	}
	d := p.InitialBackoff
	for i := 2; i < next && d < p.MaxBackoff; i++ {
		d *= 2
	}
	if d > p.MaxBackoff {
		d = p.MaxBackoff
	}
	half := d / 2
	return half + time.Duration(rnd()*float64(d-half))
}

// Outcome classifies the result of one delivery attempt.
type Outcome struct {
	StatusCode int // 0 when no response was received
	Err        error
	RetryAfter time.Duration // parsed Retry-After, if any
}

// Success reports whether the attempt succeeded (2xx).
func (o Outcome) Success() bool { return o.Err == nil && o.StatusCode >= 200 && o.StatusCode < 300 }

// Retryable reports whether a failed attempt may be retried. Network errors,
// timeouts, 408, 425, 429 and 5xx are retryable; other responses (including
// redirects, which are never followed) are treated as permanent rejections.
func (o Outcome) Retryable() bool {
	if o.Success() {
		return false
	}
	if o.Err != nil {
		return true
	}
	switch c := o.StatusCode; {
	case c == http.StatusRequestTimeout, c == http.StatusTooEarly, c == http.StatusTooManyRequests:
		return true
	case c >= 500:
		return true
	}
	return false
}

// Transition is the next state of a delivery after an attempt.
type Transition struct {
	Status        DeliveryStatus
	NextAttemptAt *time.Time
}

// NextState computes the state after attempt number attempt completes with o.
func NextState(p RetryPolicy, maxAttempts, attempt int, o Outcome, now time.Time, rnd func() float64) Transition {
	if o.Success() {
		return Transition{Status: StatusSucceeded}
	}
	if !o.Retryable() || attempt >= maxAttempts {
		return Transition{Status: StatusFailed}
	}
	delay := p.Backoff(attempt+1, rnd)
	if o.RetryAfter > delay {
		delay = min(o.RetryAfter, p.MaxBackoff)
	}
	at := now.Add(delay)
	return Transition{Status: StatusRetrying, NextAttemptAt: &at}
}
