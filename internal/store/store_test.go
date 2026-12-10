package store_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/store"
	"github.com/vikramrao1994/hookrelay/internal/testutil"
)

var ctx = context.Background()

func mkSource(t *testing.T, st *store.Store, name string, destIDs ...int64) *domain.Source {
	t.Helper()
	src := &domain.Source{Name: name, IngestToken: "tok" + name + fmt.Sprint(time.Now().UnixNano()), SignatureMode: domain.SignatureNone,
		SignatureHeader: "X-Sig", IdempotencyHeader: "Idempotency-Key", Enabled: true, SecretCiphertext: []byte{1}, SecretHint: "abcd",
		DestinationIDs: destIDs}
	if src.DestinationIDs == nil {
		src.DestinationIDs = []int64{}
	}
	if err := st.CreateSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	return src
}

func mkDest(t *testing.T, st *store.Store, name string, mutate ...func(*domain.Destination)) *domain.Destination {
	t.Helper()
	d := &domain.Destination{Name: name, URL: "https://example.com/" + name, Enabled: true, Timeout: 5 * time.Second,
		Retry: domain.RetryPolicy{MaxAttempts: 3, InitialBackoff: time.Second, MaxBackoff: time.Minute}, MaxInFlight: 64,
		SecretCipher: []byte{1}, SecretHint: "abcd", SourceIDs: []int64{}}
	for _, m := range mutate {
		m(d)
	}
	if err := st.CreateDestination(ctx, d); err != nil {
		t.Fatal(err)
	}
	return d
}

func event(src *domain.Source, key string) *domain.Event {
	return &domain.Event{ID: domain.NewID("evt", time.Now()), SourceID: src.ID, IdempotencyKey: key, Method: "POST",
		ContentType: "application/json", Headers: map[string]string{"Content-Type": "application/json"}, Body: []byte(`{"n":1}`)}
}

func TestMigrateIsIdempotent(t *testing.T) {
	st := testutil.Store(t)
	if err := st.Migrate(ctx, nil); err != nil {
		t.Fatal(err)
	}
	ok, err := st.SchemaUpToDate(ctx)
	if err != nil || !ok {
		t.Fatalf("schema not current: %v %v", ok, err)
	}
}

func TestInsertEventSchedulesDeliveriesForEnabledDestinations(t *testing.T) {
	st := testutil.Store(t)
	d1 := mkDest(t, st, "one")
	d2 := mkDest(t, st, "two")
	off := mkDest(t, st, "off", func(d *domain.Destination) { d.Enabled = false })
	src := mkSource(t, st, "src", d1.ID, d2.ID, off.ID)

	res, err := st.InsertEvent(ctx, event(src, ""))
	if err != nil {
		t.Fatal(err)
	}
	if res.Duplicate || res.Deliveries != 2 {
		t.Fatalf("got %+v, want 2 deliveries (disabled destination skipped)", res)
	}
	list, _, err := st.ListDeliveries(ctx, store.DeliveryFilter{EventID: res.EventID}, store.Page{})
	if err != nil || len(list) != 2 {
		t.Fatalf("deliveries = %d, %v", len(list), err)
	}
	for _, d := range list {
		if d.Status != domain.StatusPending || d.MaxAttempts != 3 || d.NextAttemptAt == nil {
			t.Errorf("unexpected initial delivery state %+v", d)
		}
	}
	ev, err := st.EventByID(ctx, res.EventID)
	if err != nil || string(ev.Body) != `{"n":1}` || ev.Headers["Content-Type"] != "application/json" {
		t.Fatalf("event not persisted correctly: %+v %v", ev, err)
	}
}

func TestInsertEventIsAtomic(t *testing.T) {
	st := testutil.Store(t)
	d := mkDest(t, st, "d")
	src := mkSource(t, st, "s", d.ID)
	ev := event(src, "")
	ev.Body = []byte("bad\x00") // valid bytea; force failure differently: duplicate primary key
	if _, err := st.InsertEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	// Re-inserting the same event id fails; no orphan deliveries may remain.
	if _, err := st.InsertEvent(ctx, ev); err == nil {
		t.Fatal("expected primary key violation")
	}
	list, _, _ := st.ListDeliveries(ctx, store.DeliveryFilter{EventID: ev.ID}, store.Page{})
	if len(list) != 1 {
		t.Fatalf("failed transaction left %d deliveries, want 1 (from the first insert)", len(list))
	}
}

func TestIdempotencyUnderConcurrency(t *testing.T) {
	st := testutil.Store(t)
	d := mkDest(t, st, "d")
	src := mkSource(t, st, "s", d.ID)
	other := mkSource(t, st, "other", d.ID)

	const n = 20
	var wg sync.WaitGroup
	ids := make(chan string, n)
	dups := make(chan bool, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := st.InsertEvent(ctx, event(src, "same-key"))
			if err != nil {
				t.Error(err)
				return
			}
			ids <- res.EventID
			dups <- res.Duplicate
		}()
	}
	wg.Wait()
	close(ids)
	close(dups)
	unique := map[string]bool{}
	for id := range ids {
		unique[id] = true
	}
	firsts := 0
	for d := range dups {
		if !d {
			firsts++
		}
	}
	if len(unique) != 1 || firsts != 1 {
		t.Fatalf("got %d distinct events and %d non-duplicate responses, want 1 and 1", len(unique), firsts)
	}
	events, _, _ := st.ListEvents(ctx, store.EventFilter{SourceID: src.ID}, store.Page{})
	if len(events) != 1 || events[0].DeliveryCount != 1 {
		t.Fatalf("events=%d deliveries=%d, want exactly one event with one delivery", len(events), events[0].DeliveryCount)
	}
	// Keys are scoped per source.
	res, err := st.InsertEvent(ctx, event(other, "same-key"))
	if err != nil || res.Duplicate {
		t.Fatalf("same key on another source must create an event: %+v %v", res, err)
	}
}

func TestConcurrentClaimsNeverOverlap(t *testing.T) {
	st := testutil.Store(t)
	d := mkDest(t, st, "d")
	src := mkSource(t, st, "s", d.ID)
	const events = 60
	for i := 0; i < events; i++ {
		if _, err := st.InsertEvent(ctx, event(src, "")); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	claimed := map[string]string{}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(worker string) {
			defer wg.Done()
			for {
				jobs, err := st.Claim(ctx, worker, 3, time.Minute)
				if err != nil {
					t.Error(err)
					return
				}
				if len(jobs) == 0 {
					return
				}
				mu.Lock()
				for _, j := range jobs {
					if prev, dup := claimed[j.DeliveryID]; dup {
						t.Errorf("delivery %s claimed by %s and %s", j.DeliveryID, prev, worker)
					}
					claimed[j.DeliveryID] = worker
				}
				mu.Unlock()
			}
		}(fmt.Sprintf("w%d", w))
	}
	wg.Wait()
	if len(claimed) != events {
		t.Fatalf("claimed %d deliveries, want %d", len(claimed), events)
	}
}

func TestCompleteRequiresTheLease(t *testing.T) {
	st := testutil.Store(t)
	d := mkDest(t, st, "d")
	src := mkSource(t, st, "s", d.ID)
	if _, err := st.InsertEvent(ctx, event(src, "")); err != nil {
		t.Fatal(err)
	}
	jobs, err := st.Claim(ctx, "w1", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("claim: %v %d", err, len(jobs))
	}
	j := jobs[0]
	code := 200
	result := func(worker string) *store.AttemptResult {
		return &store.AttemptResult{Worker: worker, Transition: domain.Transition{Status: domain.StatusSucceeded},
			Attempt: domain.Attempt{DeliveryID: j.DeliveryID, Number: j.Attempt, StartedAt: time.Now(), DurationMS: 5, StatusCode: &code}}
	}
	if held, err := st.Complete(ctx, result("intruder")); err != nil || held {
		t.Fatalf("a worker without the lease completed the delivery (held=%v err=%v)", held, err)
	}
	if held, err := st.Complete(ctx, result("w1")); err != nil || !held {
		t.Fatalf("lease holder could not complete: held=%v err=%v", held, err)
	}
	if held, _ := st.Complete(ctx, result("w1")); held {
		t.Fatal("completing twice must be a no-op")
	}
	dl, _ := st.DeliveryByID(ctx, j.DeliveryID)
	atts, _ := st.AttemptsForDelivery(ctx, j.DeliveryID)
	if dl.Status != domain.StatusSucceeded || dl.CompletedAt == nil || len(atts) != 1 {
		t.Fatalf("status=%s completed=%v attempts=%d", dl.Status, dl.CompletedAt, len(atts))
	}
}

func TestRetryingDeliveryIsNotClaimedBeforeDue(t *testing.T) {
	st := testutil.Store(t)
	d := mkDest(t, st, "d")
	src := mkSource(t, st, "s", d.ID)
	_, _ = st.InsertEvent(ctx, event(src, ""))
	jobs, _ := st.Claim(ctx, "w", 1, time.Minute)
	later := time.Now().Add(time.Hour)
	code := 503
	_, err := st.Complete(ctx, &store.AttemptResult{Worker: "w",
		Transition: domain.Transition{Status: domain.StatusRetrying, NextAttemptAt: &later},
		Attempt:    domain.Attempt{DeliveryID: jobs[0].DeliveryID, Number: 1, StartedAt: time.Now(), StatusCode: &code, Retryable: true}})
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := st.Claim(ctx, "w", 1, time.Minute); len(again) != 0 {
		t.Fatal("delivery claimed before its retry time")
	}
	if err := st.Exec(ctx, "UPDATE deliveries SET next_attempt_at = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	again, _ := st.Claim(ctx, "w", 1, time.Minute)
	if len(again) != 1 || again[0].Attempt != 2 {
		t.Fatalf("due retry not claimed correctly: %+v", again)
	}
}

func TestRecoverExpiredLeases(t *testing.T) {
	st := testutil.Store(t)
	d := mkDest(t, st, "d", func(d *domain.Destination) { d.Retry.MaxAttempts = 2 })
	src := mkSource(t, st, "s", d.ID)
	_, _ = st.InsertEvent(ctx, event(src, ""))
	_, _ = st.InsertEvent(ctx, event(src, ""))
	jobs, _ := st.Claim(ctx, "crashed-worker", 2, time.Minute)
	if len(jobs) != 2 {
		t.Fatalf("claimed %d", len(jobs))
	}
	// Exhaust one delivery's attempts so recovery must fail it.
	if err := st.Exec(ctx, "UPDATE deliveries SET attempt_count = 2 WHERE id = $1", jobs[1].DeliveryID); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.RecoverExpired(ctx, 10); n != 0 {
		t.Fatal("unexpired leases must not be recovered")
	}
	if err := st.Exec(ctx, "UPDATE deliveries SET locked_until = now() - interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	n, err := st.RecoverExpired(ctx, 10)
	if err != nil || n != 2 {
		t.Fatalf("recovered %d, %v", n, err)
	}
	a, _ := st.DeliveryByID(ctx, jobs[0].DeliveryID)
	b, _ := st.DeliveryByID(ctx, jobs[1].DeliveryID)
	if a.Status != domain.StatusRetrying || b.Status != domain.StatusFailed {
		t.Fatalf("statuses after recovery: %s, %s", a.Status, b.Status)
	}
	atts, _ := st.AttemptsForDelivery(ctx, a.ID)
	if len(atts) != 1 || atts[0].Error == "" || !atts[0].Retryable {
		t.Fatalf("interrupted attempt not recorded: %+v", atts)
	}
	again, _ := st.Claim(ctx, "w2", 5, time.Minute)
	if len(again) != 1 || again[0].DeliveryID != a.ID || again[0].Attempt != 2 {
		t.Fatalf("recovered delivery not re-claimable: %+v", again)
	}
}

func TestClaimIsolatesDestinations(t *testing.T) {
	st := testutil.Store(t)
	slow := mkDest(t, st, "slow", func(d *domain.Destination) { d.MaxInFlight = 2 })
	healthy := mkDest(t, st, "healthy")
	off := mkDest(t, st, "off")
	src := mkSource(t, st, "s", slow.ID, healthy.ID, off.ID)
	for i := 0; i < 5; i++ {
		_, _ = st.InsertEvent(ctx, event(src, ""))
	}
	if err := st.SetDestinationEnabled(ctx, off.ID, false); err != nil {
		t.Fatal(err)
	}
	// Workers claim one delivery at a time (as the engine does).
	per := map[int64]int{}
	for {
		jobs, err := st.Claim(ctx, "w", 1, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs) == 0 {
			break
		}
		per[jobs[0].DestinationID]++
	}
	if per[off.ID] != 0 {
		t.Errorf("claimed %d deliveries for a disabled destination", per[off.ID])
	}
	if per[healthy.ID] != 5 {
		t.Errorf("healthy destination got %d, want all 5 despite the slow one being saturated", per[healthy.ID])
	}
	if per[slow.ID] != 2 {
		t.Errorf("slow destination has %d in flight, want its limit of 2", per[slow.ID])
	}
}

func TestReplayPreservesHistory(t *testing.T) {
	st := testutil.Store(t)
	d := mkDest(t, st, "d")
	src := mkSource(t, st, "s", d.ID)
	res, _ := st.InsertEvent(ctx, event(src, ""))
	orig, _, _ := st.ListDeliveries(ctx, store.DeliveryFilter{EventID: res.EventID}, store.Page{})
	nd, err := st.CreateReplay(ctx, store.ReplayRequest{EventID: res.EventID, DestinationID: d.ID, OriginalDelivery: orig[0].ID, Reason: "fixed"})
	if err != nil {
		t.Fatal(err)
	}
	if nd.ID == orig[0].ID || !nd.IsReplay() || nd.ReplayOf != orig[0].ID || nd.Status != domain.StatusPending {
		t.Fatalf("replay delivery %+v", nd)
	}
	still, _ := st.DeliveryByID(ctx, orig[0].ID)
	if still.Status != orig[0].Status || still.IsReplay() {
		t.Fatal("original delivery was modified")
	}
	reps, _ := st.ReplaysForEvent(ctx, res.EventID)
	if len(reps) != 1 || reps[0].NewDelivery != nd.ID || reps[0].Reason != "fixed" {
		t.Fatalf("replay history %+v", reps)
	}
	if list, _, _ := st.ListDeliveries(ctx, store.DeliveryFilter{ReplaysOnly: true}, store.Page{}); len(list) != 1 {
		t.Fatal("replay filter")
	}
	if list, _, _ := st.ListDeliveries(ctx, store.DeliveryFilter{NotReplayed: true}, store.Page{}); len(list) != 1 || list[0].ID != nd.ID {
		t.Fatalf("NotReplayed filter returned %d", len(list))
	}
}

func TestEventSearchAndFilters(t *testing.T) {
	st := testutil.Store(t)
	d := mkDest(t, st, "d")
	a := mkSource(t, st, "a", d.ID)
	b := mkSource(t, st, "b")
	e1 := event(a, "key-1")
	e1.Body = []byte(`{"customer":"ada@example.com"}`)
	r1, _ := st.InsertEvent(ctx, e1)
	_, _ = st.InsertEvent(ctx, event(b, ""))

	check := func(name string, f store.EventFilter, want int) {
		t.Helper()
		got, _, err := st.ListEvents(ctx, f, store.Page{})
		if err != nil || len(got) != want {
			t.Errorf("%s: got %d (%v), want %d", name, len(got), err, want)
		}
	}
	check("all", store.EventFilter{}, 2)
	check("by source", store.EventFilter{SourceID: b.ID}, 1)
	check("by destination", store.EventFilter{DestinationID: d.ID}, 1)
	check("by status", store.EventFilter{Status: domain.StatusPending}, 1)
	check("payload text", store.EventFilter{Query: "ada@example"}, 1)
	check("idempotency key", store.EventFilter{Query: "key-1"}, 1)
	check("event id", store.EventFilter{Query: r1.EventID}, 1)
	check("like metacharacters are literal", store.EventFilter{Query: "%"}, 0)
	future := time.Now().Add(time.Hour)
	check("date range", store.EventFilter{From: &future}, 0)

	page1, more, _ := st.ListEvents(ctx, store.EventFilter{}, store.Page{Limit: 1})
	if len(page1) != 1 || !more {
		t.Errorf("pagination: %d more=%v", len(page1), more)
	}
}

func TestPurgeKeepsUnfinishedDeliveries(t *testing.T) {
	st := testutil.Store(t)
	d := mkDest(t, st, "d")
	src := mkSource(t, st, "s", d.ID)
	done, _ := st.InsertEvent(ctx, event(src, ""))
	pending, _ := st.InsertEvent(ctx, event(src, ""))
	if err := st.Exec(ctx, `UPDATE deliveries SET status = 'succeeded', completed_at = now(), next_attempt_at = NULL WHERE event_id = $1`, done.EventID); err != nil {
		t.Fatal(err)
	}
	if err := st.Exec(ctx, `UPDATE events SET received_at = now() - interval '40 days'`); err != nil {
		t.Fatal(err)
	}
	n, err := st.PurgeEvents(ctx, time.Now().Add(-30*24*time.Hour), 100)
	if err != nil || n != 1 {
		t.Fatalf("purged %d, %v", n, err)
	}
	if _, err := st.EventByID(ctx, pending.EventID); err != nil {
		t.Fatal("event with a pending delivery was purged")
	}
	if _, err := st.EventByID(ctx, done.EventID); err != domain.ErrNotFound {
		t.Fatalf("completed old event not purged: %v", err)
	}
}

func TestLastAdminCannotBeRemoved(t *testing.T) {
	st := testutil.Store(t)
	u := &domain.User{Email: "a@example.com", Role: domain.RoleAdmin, PasswordHash: "x"}
	if err := st.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserRole(ctx, u.ID, domain.RoleViewer); err == nil {
		t.Fatal("demoted the last admin")
	}
	if err := st.DeleteUser(ctx, u.ID); err == nil {
		t.Fatal("deleted the last admin")
	}
	dup := &domain.User{Email: "A@EXAMPLE.COM", Role: domain.RoleViewer, PasswordHash: "x"}
	if err := st.CreateUser(ctx, dup); err == nil {
		t.Fatal("emails must be unique case-insensitively")
	}
}
