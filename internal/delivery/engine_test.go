package delivery_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/app"
	"github.com/vikramrao1994/hookrelay/internal/config"
	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/platform/signature"
	"github.com/vikramrao1994/hookrelay/internal/service"
	"github.com/vikramrao1994/hookrelay/internal/testutil"
)

var (
	ctx   = context.Background()
	admin = &domain.Principal{Role: domain.RoleAdmin}
)

type receiver struct {
	srv     *httptest.Server
	mu      sync.Mutex
	hits    []*http.Request
	bodies  [][]byte
	respond func(n int, w http.ResponseWriter, r *http.Request)
}

func newReceiver(t *testing.T, respond func(n int, w http.ResponseWriter, r *http.Request)) *receiver {
	rc := &receiver{respond: respond}
	rc.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rc.mu.Lock()
		rc.hits = append(rc.hits, r)
		rc.bodies = append(rc.bodies, b)
		n := len(rc.hits)
		rc.mu.Unlock()
		if rc.respond != nil {
			rc.respond(n, w, r)
		}
	}))
	t.Cleanup(rc.srv.Close)
	return rc
}

func (rc *receiver) count() int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return len(rc.hits)
}

type fixture struct {
	app  *app.App
	svc  *service.Service
	src  *service.SourceWithSecret
	dest *service.DestinationWithSecret
}

func setup(t *testing.T, url string, retry domain.RetryPolicy) *fixture {
	t.Helper()
	a := testutil.App(t, nil)
	d, err := a.Service.CreateDestination(ctx, admin, domain.DestinationInput{Name: "d", URL: url, Enabled: true,
		Timeout: time.Second, Retry: retry, Headers: []domain.Header{{Name: "Authorization", Value: "Bearer dest-token"}}})
	if err != nil {
		t.Fatal(err)
	}
	src, err := a.Service.CreateSource(ctx, admin, domain.SourceInput{Name: "s", Enabled: true,
		SignatureMode: domain.SignatureNone, DestinationIDs: []int64{d.ID}})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{app: a, svc: a.Service, src: src, dest: d}
}

func (f *fixture) send(t *testing.T, body string) string {
	t.Helper()
	out, err := f.svc.Ingest(ctx, service.IngestRequest{Token: f.src.IngestToken, Method: "POST",
		Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	return out.EventID
}

func (f *fixture) delivery(t *testing.T, eventID string) *service.DeliveryDetail {
	t.Helper()
	list, _, err := f.svc.ListDeliveries(ctx, admin, service.DeliveryFilter{EventID: eventID}, service.Page{})
	if err != nil || len(list) == 0 {
		t.Fatalf("no delivery for %s: %v", eventID, err)
	}
	d, err := f.svc.Delivery(ctx, admin, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (f *fixture) waitStatus(t *testing.T, eventID string, want domain.DeliveryStatus) *service.DeliveryDetail {
	t.Helper()
	var d *service.DeliveryDetail
	testutil.Eventually(t, 10*time.Second, "delivery status "+string(want), func() bool {
		d = f.delivery(t, eventID)
		return d.Status == want
	})
	return d
}

var fast = domain.RetryPolicy{MaxAttempts: 3, InitialBackoff: time.Second, MaxBackoff: time.Second}

func TestSuccessfulDeliveryIsSignedAndCarriesHeaders(t *testing.T) {
	rc := newReceiver(t, func(_ int, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	f := setup(t, rc.srv.URL+"/hook", fast)
	f.app.Start()
	ev := f.send(t, `{"a":1}`)
	d := f.waitStatus(t, ev, domain.StatusSucceeded)

	if d.AttemptCount != 1 || len(d.Attempts) != 1 || *d.Attempts[0].StatusCode != 204 {
		t.Fatalf("attempts: %+v", d.Attempts)
	}
	r := rc.hits[0]
	if r.Header.Get("Authorization") != "Bearer dest-token" || r.Header.Get("X-HookRelay-Event-Id") != ev ||
		r.Header.Get("X-HookRelay-Delivery-Id") != d.ID || r.Header.Get("X-HookRelay-Attempt") != "1" ||
		r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("unexpected request headers: %v", r.Header)
	}
	if err := signature.VerifyTimestamped(r.Header.Get("X-HookRelay-Signature"), rc.bodies[0], time.Now(), time.Minute, []byte(f.dest.Secret)); err != nil {
		t.Errorf("outbound signature invalid: %v", err)
	}
	if string(rc.bodies[0]) != `{"a":1}` {
		t.Errorf("body forwarded as %q", rc.bodies[0])
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	rc := newReceiver(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n < 3 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	})
	f := setup(t, rc.srv.URL, fast)
	f.app.Start()
	ev := f.send(t, `{}`)
	d := f.waitStatus(t, ev, domain.StatusSucceeded)
	if d.AttemptCount != 3 || len(d.Attempts) != 3 {
		t.Fatalf("attempt count %d, attempts %d", d.AttemptCount, len(d.Attempts))
	}
	if *d.Attempts[0].StatusCode != 503 || !d.Attempts[0].Retryable || *d.Attempts[2].StatusCode != 200 {
		t.Errorf("attempt history: %+v %+v", d.Attempts[0], d.Attempts[2])
	}
	if got := rc.hits[2].Header.Get("X-HookRelay-Attempt"); got != "3" {
		t.Errorf("attempt header %q", got)
	}
}

func TestExhaustedRetriesFail(t *testing.T) {
	rc := newReceiver(t, func(_ int, w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", 500) })
	f := setup(t, rc.srv.URL, domain.RetryPolicy{MaxAttempts: 2, InitialBackoff: time.Second, MaxBackoff: time.Second})
	f.app.Start()
	ev := f.send(t, `{}`)
	d := f.waitStatus(t, ev, domain.StatusFailed)
	if d.AttemptCount != 2 || rc.count() != 2 || d.CompletedAt == nil || d.LastError == "" {
		t.Fatalf("attempts=%d hits=%d completed=%v err=%q", d.AttemptCount, rc.count(), d.CompletedAt, d.LastError)
	}
}

func TestNonRetryableResponseFailsImmediately(t *testing.T) {
	rc := newReceiver(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad", http.StatusUnprocessableEntity)
	})
	f := setup(t, rc.srv.URL, fast)
	f.app.Start()
	ev := f.send(t, `{}`)
	d := f.waitStatus(t, ev, domain.StatusFailed)
	if d.AttemptCount != 1 || d.Attempts[0].Retryable {
		t.Fatalf("422 should fail without retry: %+v", d.Attempts)
	}
}

func TestManualReplayAfterFailure(t *testing.T) {
	var healthy atomic.Bool
	rc := newReceiver(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			http.Error(w, "down", 500)
		}
	})
	f := setup(t, rc.srv.URL, domain.RetryPolicy{MaxAttempts: 1, InitialBackoff: time.Second, MaxBackoff: time.Second})
	f.app.Start()
	ev := f.send(t, `{}`)
	orig := f.waitStatus(t, ev, domain.StatusFailed)

	healthy.Store(true)
	replay, err := f.svc.ReplayDelivery(ctx, admin, orig.ID, "receiver fixed")
	if err != nil {
		t.Fatal(err)
	}
	f.app.Engine.Wake()
	testutil.Eventually(t, 10*time.Second, "replay to succeed", func() bool {
		d, _ := f.svc.Delivery(ctx, admin, replay.ID)
		return d.Status == domain.StatusSucceeded
	})
	got, _ := f.svc.Delivery(ctx, admin, replay.ID)
	if got.Replay == nil || got.Replay.Reason != "receiver fixed" || got.ReplayOf != orig.ID {
		t.Errorf("replay provenance missing: %+v", got.Replay)
	}
	if rc.hits[1].Header.Get("X-HookRelay-Replay") != "true" || rc.hits[1].Header.Get("X-HookRelay-Event-Id") != ev {
		t.Error("replayed request must carry the original event id and the replay marker")
	}
	still, _ := f.svc.Delivery(ctx, admin, orig.ID)
	if still.Status != domain.StatusFailed || len(still.Attempts) != 1 || len(still.Replays) != 1 {
		t.Errorf("original delivery changed or unlinked: %+v", still)
	}
}

// A crash mid-request leaves a delivery "processing". After the lease expires
// a new engine (e.g. after restart) records the interrupted attempt and
// delivers it.
func TestInterruptedDeliveryIsRecovered(t *testing.T) {
	rc := newReceiver(t, nil)
	f := setup(t, rc.srv.URL, fast)
	ev := f.send(t, `{}`)
	jobs, err := f.app.Store.Claim(ctx, "dead-worker", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("claim: %v", err)
	}
	if err := f.app.Store.Exec(ctx, "UPDATE deliveries SET locked_until = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	f.app.Start() // the reaper runs immediately on start
	d := f.waitStatus(t, ev, domain.StatusSucceeded)
	if d.AttemptCount != 2 || len(d.Attempts) != 2 || d.Attempts[0].StatusCode != nil || d.Attempts[0].Error == "" {
		t.Fatalf("expected an interrupted attempt then a successful one: %+v", d.Attempts)
	}
	if rc.count() != 1 {
		t.Fatalf("receiver hit %d times", rc.count())
	}
}

func TestPendingDeliveriesSurviveRestart(t *testing.T) {
	rc := newReceiver(t, nil)
	f := setup(t, rc.srv.URL, fast)
	ev := f.send(t, `{}`) // accepted while no workers run ("down")
	if f.delivery(t, ev).Status != domain.StatusPending {
		t.Fatal("expected pending")
	}
	f.app.Start()
	f.waitStatus(t, ev, domain.StatusSucceeded)
}

func TestGracefulShutdownFinishesInFlightWork(t *testing.T) {
	release := make(chan struct{})
	rc := newReceiver(t, func(_ int, w http.ResponseWriter, _ *http.Request) { <-release })
	f := setup(t, rc.srv.URL, fast)
	f.app.Start()
	ev := f.send(t, `{}`)
	testutil.Eventually(t, 5*time.Second, "request in flight", func() bool { return rc.count() == 1 })

	done := make(chan error, 1)
	go func() {
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		done <- f.app.Engine.Shutdown(sctx)
	}()
	time.Sleep(100 * time.Millisecond)
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if d := f.delivery(t, ev); d.Status != domain.StatusSucceeded {
		t.Fatalf("in-flight delivery not completed before shutdown: %s", d.Status)
	}
}

func TestShutdownDeadlineRequeuesInFlightWork(t *testing.T) {
	rc := newReceiver(t, func(_ int, w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	f := setup(t, rc.srv.URL, domain.RetryPolicy{MaxAttempts: 3, InitialBackoff: time.Hour, MaxBackoff: time.Hour})
	f.app.Start()
	ev := f.send(t, `{}`)
	testutil.Eventually(t, 5*time.Second, "request in flight", func() bool { return rc.count() == 1 })
	sctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	_ = f.app.Engine.Shutdown(sctx)
	d := f.delivery(t, ev)
	if d.Status != domain.StatusRetrying || d.NextAttemptAt == nil || time.Until(*d.NextAttemptAt) > time.Minute {
		t.Fatalf("cancelled delivery should be retried promptly after restart: %s next=%v", d.Status, d.NextAttemptAt)
	}
}

func TestFailingDestinationDoesNotBlockHealthyOne(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	slow := newReceiver(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	})
	healthy := newReceiver(t, nil)
	a := testutil.App(t, func(c *config.Config) { c.Workers = 4 })
	sd, _ := a.Service.CreateDestination(ctx, admin, domain.DestinationInput{Name: "slow", URL: slow.srv.URL, Enabled: true, Timeout: 30 * time.Second, MaxInFlight: 2})
	hd, _ := a.Service.CreateDestination(ctx, admin, domain.DestinationInput{Name: "healthy", URL: healthy.srv.URL, Enabled: true})
	src, _ := a.Service.CreateSource(ctx, admin, domain.SourceInput{Name: "s", Enabled: true, SignatureMode: domain.SignatureNone, DestinationIDs: []int64{sd.ID, hd.ID}})
	a.Start()
	for i := 0; i < 10; i++ {
		if _, err := a.Service.Ingest(ctx, service.IngestRequest{Token: src.IngestToken, Method: "POST", Header: http.Header{}, Body: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
	}
	testutil.Eventually(t, 10*time.Second, "healthy destination to receive all events", func() bool { return healthy.count() == 10 })
	if n := slow.count(); n > 3 {
		t.Errorf("slow destination occupied %d workers; its limit is 2", n)
	}
}
