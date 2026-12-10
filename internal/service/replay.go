package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/store"
)

// MaxBulkReplay caps how many deliveries one bulk replay may create.
const MaxBulkReplay = 500

func cleanReason(r string) (string, error) {
	r = strings.TrimSpace(r)
	if len(r) > 500 {
		return "", domain.Invalid("reason", "must be at most 500 characters")
	}
	return r, nil
}

// ReplayDelivery redelivers a completed delivery's event to the same
// destination as a new, linked delivery. In-flight deliveries cannot be
// replayed (they are still being retried).
func (s *Service) ReplayDelivery(ctx context.Context, actor *domain.Principal, deliveryID, reason string) (*domain.Delivery, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	reason, err := cleanReason(reason)
	if err != nil {
		return nil, err
	}
	d, err := s.store.DeliveryByID(ctx, deliveryID)
	if err != nil {
		return nil, err
	}
	if !d.Status.Terminal() {
		return nil, fmt.Errorf("%w: delivery is %s; wait for it to finish before replaying", domain.ErrConflict, d.Status)
	}
	return s.store.CreateReplay(ctx, store.ReplayRequest{
		EventID: d.EventID, DestinationID: d.DestinationID, OriginalDelivery: d.ID, RequestedBy: actor.UserID, Reason: reason,
	})
}

// ReplayEvent delivers an event to a chosen destination (which need not be
// linked to the event's source).
func (s *Service) ReplayEvent(ctx context.Context, actor *domain.Principal, eventID string, destinationID int64, reason string) (*domain.Delivery, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	reason, err := cleanReason(reason)
	if err != nil {
		return nil, err
	}
	return s.store.CreateReplay(ctx, store.ReplayRequest{
		EventID: eventID, DestinationID: destinationID, RequestedBy: actor.UserID, Reason: reason,
	})
}

// BulkReplayResult summarizes a bulk replay.
type BulkReplayResult struct {
	Replayed []*domain.Delivery
	Skipped  []string // ids that were not failed or not found
}

// ReplayDeliveries replays each listed delivery that is currently failed.
func (s *Service) ReplayDeliveries(ctx context.Context, actor *domain.Principal, ids []string, reason string) (*BulkReplayResult, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, domain.Invalid("delivery_ids", "select at least one delivery")
	}
	if len(ids) > MaxBulkReplay {
		return nil, domain.Invalid("delivery_ids", "at most %d deliveries per request", MaxBulkReplay)
	}
	reason, err := cleanReason(reason)
	if err != nil {
		return nil, err
	}
	res := &BulkReplayResult{}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		d, err := s.store.DeliveryByID(ctx, id)
		if err != nil || d.Status != domain.StatusFailed {
			res.Skipped = append(res.Skipped, id)
			continue
		}
		nd, err := s.store.CreateReplay(ctx, store.ReplayRequest{
			EventID: d.EventID, DestinationID: d.DestinationID, OriginalDelivery: d.ID, RequestedBy: actor.UserID, Reason: reason,
		})
		if err != nil {
			return res, err
		}
		res.Replayed = append(res.Replayed, nd)
	}
	return res, nil
}

// ReplayFailed replays failed deliveries matching f that have not already
// been replayed, up to MaxBulkReplay.
func (s *Service) ReplayFailed(ctx context.Context, actor *domain.Principal, f DeliveryFilter, reason string) (*BulkReplayResult, error) {
	if err := requireWrite(actor); err != nil {
		return nil, err
	}
	f.Statuses = []domain.DeliveryStatus{domain.StatusFailed}
	f.NotReplayed = true
	list, _, err := s.store.ListDeliveries(ctx, f, store.Page{Limit: MaxBulkReplay})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return &BulkReplayResult{}, nil
	}
	ids := make([]string, len(list))
	for i, d := range list {
		ids[i] = d.ID
	}
	return s.ReplayDeliveries(ctx, actor, ids, reason)
}
