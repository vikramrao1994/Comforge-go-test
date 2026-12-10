package service

import (
	"context"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
)

// ListEvents returns a page of events.
func (s *Service) ListEvents(ctx context.Context, actor *domain.Principal, f EventFilter, p Page) ([]*domain.Event, bool, error) {
	if err := requireRead(actor); err != nil {
		return nil, false, err
	}
	return s.store.ListEvents(ctx, f, p)
}

// Event loads an event with its payload.
func (s *Service) Event(ctx context.Context, actor *domain.Principal, id string) (*domain.Event, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	return s.store.EventByID(ctx, id)
}

// ListDeliveries returns a page of deliveries.
func (s *Service) ListDeliveries(ctx context.Context, actor *domain.Principal, f DeliveryFilter, p Page) ([]*domain.Delivery, bool, error) {
	if err := requireRead(actor); err != nil {
		return nil, false, err
	}
	return s.store.ListDeliveries(ctx, f, p)
}

// DeliveryDetail is a delivery with its attempts and replay provenance.
type DeliveryDetail struct {
	*domain.Delivery
	Attempts []*domain.Attempt
	Replay   *domain.Replay     // set when this delivery is a replay
	Replays  []*domain.Delivery // replays of this delivery
}

// Delivery loads a delivery with its attempts.
func (s *Service) Delivery(ctx context.Context, actor *domain.Principal, id string) (*DeliveryDetail, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	d, err := s.store.DeliveryByID(ctx, id)
	if err != nil {
		return nil, err
	}
	out := &DeliveryDetail{Delivery: d}
	if out.Attempts, err = s.store.AttemptsForDelivery(ctx, id); err != nil {
		return nil, err
	}
	if d.ReplayID != nil {
		if out.Replay, err = s.store.ReplayInfo(ctx, *d.ReplayID); err != nil {
			return nil, err
		}
	}
	all, _, err := s.store.ListDeliveries(ctx, DeliveryFilter{EventID: d.EventID, ReplaysOnly: true}, Page{Limit: 100})
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if r.ReplayOf == d.ID {
			out.Replays = append(out.Replays, r)
		}
	}
	return out, nil
}

// EventReplays lists replay requests for an event.
func (s *Service) EventReplays(ctx context.Context, actor *domain.Principal, eventID string) ([]*domain.Replay, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	return s.store.ReplaysForEvent(ctx, eventID)
}

// Window is a dashboard time range.
type Window struct {
	Key    string
	Label  string
	Span   time.Duration
	Bucket time.Duration
}

// Windows are the selectable overview ranges.
var Windows = []Window{
	{"24h", "Last 24 hours", 24 * time.Hour, time.Hour},
	{"7d", "Last 7 days", 7 * 24 * time.Hour, 6 * time.Hour},
	{"30d", "Last 30 days", 30 * 24 * time.Hour, 24 * time.Hour},
}

// WindowByKey returns the window for key, defaulting to 24h.
func WindowByKey(key string) Window {
	for _, w := range Windows {
		if w.Key == key {
			return w
		}
	}
	return Windows[0]
}

// OverviewData feeds the dashboard.
type OverviewData struct {
	Window         Window
	Stats          *Overview
	Activity       []ActivityBucket
	RecentFailures []*domain.Delivery
	RecentEvents   []*domain.Event
}

// Overview gathers dashboard data for a window.
func (s *Service) Overview(ctx context.Context, actor *domain.Principal, w Window) (*OverviewData, error) {
	if err := requireRead(actor); err != nil {
		return nil, err
	}
	since := s.now().Add(-w.Span)
	out := &OverviewData{Window: w}
	var err error
	if out.Stats, err = s.store.Overview(ctx, since); err != nil {
		return nil, err
	}
	if out.Activity, err = s.store.Activity(ctx, since, w.Bucket); err != nil {
		return nil, err
	}
	if out.RecentFailures, _, err = s.store.ListDeliveries(ctx, DeliveryFilter{Statuses: []domain.DeliveryStatus{domain.StatusFailed, domain.StatusRetrying}}, Page{Limit: 6}); err != nil {
		return nil, err
	}
	if out.RecentEvents, _, err = s.store.ListEvents(ctx, EventFilter{}, Page{Limit: 8}); err != nil {
		return nil, err
	}
	return out, nil
}
