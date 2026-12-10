// Package api serves HookRelay's REST API under /api/v1. It is documented in
// openapi.yaml (served at /api/openapi.yaml). Clients authenticate with "Authorization: Bearer hr_…"
// API tokens, or with a dashboard session cookie plus an X-CSRF-Token header
// for state-changing requests.
package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/http/httpx"
	"github.com/vikramrao1994/hookrelay/internal/service"
)

// SessionCookie is the dashboard session cookie name.
const SessionCookie = "hookrelay_session"

// API holds dependencies.
type API struct {
	Svc     *service.Service
	Log     *slog.Logger
	BaseURL *url.URL
	OnWork  func() // wakes local workers after replays (optional)
}

// Routes registers handlers on mux.
func (a *API) Routes(mux *http.ServeMux) {
	h := func(pattern string, fn func(http.ResponseWriter, *http.Request, *domain.Principal) error) {
		mux.Handle(pattern, a.auth(fn))
	}
	h("GET /api/v1/me", a.me)

	h("GET /api/v1/sources", a.listSources)
	h("POST /api/v1/sources", a.createSource)
	h("GET /api/v1/sources/{id}", a.getSource)
	h("PUT /api/v1/sources/{id}", a.updateSource)
	h("DELETE /api/v1/sources/{id}", a.deleteSource)
	h("POST /api/v1/sources/{id}/rotate-secret", a.rotateSourceSecret)

	h("GET /api/v1/destinations", a.listDestinations)
	h("POST /api/v1/destinations", a.createDestination)
	h("GET /api/v1/destinations/{id}", a.getDestination)
	h("PUT /api/v1/destinations/{id}", a.updateDestination)
	h("DELETE /api/v1/destinations/{id}", a.deleteDestination)
	h("POST /api/v1/destinations/{id}/rotate-secret", a.rotateDestinationSecret)
	h("POST /api/v1/destinations/{id}/test", a.testDestination)

	h("GET /api/v1/events", a.listEvents)
	h("GET /api/v1/events/{id}", a.getEvent)
	h("POST /api/v1/events/{id}/replay", a.replayEvent)

	h("GET /api/v1/deliveries", a.listDeliveries)
	h("GET /api/v1/deliveries/{id}", a.getDelivery)
	h("POST /api/v1/deliveries/{id}/replay", a.replayDelivery)
	h("POST /api/v1/deliveries/replay", a.bulkReplay)

	h("GET /api/v1/stats/overview", a.overview)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteProblem(w, r, http.StatusNotFound, "no such endpoint; see /api/openapi.yaml")
	})
}

// auth authenticates the request and enforces CSRF for cookie sessions.
func (a *API) auth(fn func(http.ResponseWriter, *http.Request, *domain.Principal) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p *domain.Principal
		var err error
		if authz := r.Header.Get("Authorization"); authz != "" {
			token, ok := strings.CutPrefix(authz, "Bearer ")
			if !ok {
				httpx.WriteProblem(w, r, http.StatusUnauthorized, "use Authorization: Bearer <token>")
				return
			}
			p, err = a.Svc.AuthenticateAPIToken(r.Context(), strings.TrimSpace(token))
		} else if c, cerr := r.Cookie(SessionCookie); cerr == nil {
			p, err = a.Svc.AuthenticateSession(r.Context(), c.Value)
			if err == nil && !httpx.IsSafeMethod(r.Method) {
				if !httpx.SameOrigin(r, a.BaseURL) || !httpx.CSRFValid(p, r.Header.Get("X-CSRF-Token")) {
					httpx.WriteProblem(w, r, http.StatusForbidden, "missing or invalid CSRF token")
					return
				}
			}
		} else {
			err = domain.ErrUnauthorized
		}
		if err != nil {
			if errors.Is(err, domain.ErrUnauthorized) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="hookrelay"`)
			}
			httpx.WriteError(w, r, a.Log, err)
			return
		}
		ctx := httpx.WithPrincipal(r.Context(), p)
		if err := fn(w, r.WithContext(ctx), p); err != nil {
			httpx.WriteError(w, r, a.Log, err)
		}
	})
}

func decode(r *http.Request, v any) error {
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		return domain.Invalid("", "Content-Type must be application/json")
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return domain.Invalid("", "invalid JSON body: %s", err.Error())
	}
	return nil
}

func pathID(r *http.Request) (int64, error) {
	id := httpx.ParseInt64(r.PathValue("id"))
	if id == 0 {
		return 0, domain.ErrNotFound
	}
	return id, nil
}

func (a *API) me(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"user_id": p.UserID, "email": p.Email, "role": p.Role,
		"auth": map[bool]string{true: "api_token", false: "session"}[p.TokenID != 0]})
	return nil
}

func (a *API) listSources(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	list, err := a.Svc.ListSources(r.Context(), p, r.URL.Query().Get("q"))
	if err != nil {
		return err
	}
	out := make([]sourceJSON, len(list))
	for i, s := range list {
		out[i] = toSource(a.Svc, s.Source)
		n := s.Events24h
		out[i].Events24h, out[i].LastEventAt = &n, s.LastEventAt
	}
	httpx.WriteJSON(w, http.StatusOK, listJSON[sourceJSON]{Data: out})
	return nil
}

func (a *API) createSource(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	var in sourceInputJSON
	if err := decode(r, &in); err != nil {
		return err
	}
	src, err := a.Svc.CreateSource(r.Context(), p, in.toDomain())
	if err != nil {
		return err
	}
	out := toSource(a.Svc, src.Source)
	out.SigningSecret = src.Secret
	httpx.WriteJSON(w, http.StatusCreated, out)
	return nil
}

func (a *API) getSource(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	src, err := a.Svc.Source(r.Context(), p, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, toSource(a.Svc, src))
	return nil
}

func (a *API) updateSource(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in sourceInputJSON
	if err := decode(r, &in); err != nil {
		return err
	}
	src, err := a.Svc.UpdateSource(r.Context(), p, id, in.toDomain())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, toSource(a.Svc, src))
	return nil
}

func (a *API) deleteSource(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Svc.DeleteSource(r.Context(), p, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) rotateSourceSecret(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in struct {
		KeepPrevious bool `json:"keep_previous"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			return err
		}
	}
	src, err := a.Svc.RotateSourceSecret(r.Context(), p, id, in.KeepPrevious)
	if err != nil {
		return err
	}
	out := toSource(a.Svc, src.Source)
	out.SigningSecret = src.Secret
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *API) listDestinations(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	list, err := a.Svc.ListDestinations(r.Context(), p, r.URL.Query().Get("q"))
	if err != nil {
		return err
	}
	out := make([]destinationJSON, len(list))
	for i, d := range list {
		out[i] = toDestinationSummary(d)
	}
	httpx.WriteJSON(w, http.StatusOK, listJSON[destinationJSON]{Data: out})
	return nil
}

func (a *API) createDestination(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	var in destinationInputJSON
	if err := decode(r, &in); err != nil {
		return err
	}
	d, err := a.Svc.CreateDestination(r.Context(), p, in.toDomain())
	if err != nil {
		return err
	}
	out := toDestination(d.Destination)
	out.SigningSecret = d.Secret
	httpx.WriteJSON(w, http.StatusCreated, out)
	return nil
}

func (a *API) getDestination(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	d, err := a.Svc.Destination(r.Context(), p, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, toDestinationSummary(d))
	return nil
}

func (a *API) updateDestination(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var in destinationInputJSON
	if err := decode(r, &in); err != nil {
		return err
	}
	d, err := a.Svc.UpdateDestination(r.Context(), p, id, in.toDomain())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, toDestination(d))
	return nil
}

func (a *API) deleteDestination(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if err := a.Svc.DeleteDestination(r.Context(), p, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) rotateDestinationSecret(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	d, err := a.Svc.RotateDestinationSecret(r.Context(), p, id)
	if err != nil {
		return err
	}
	out := toDestination(d.Destination)
	out.SigningSecret = d.Secret
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (a *API) testDestination(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	res, err := a.Svc.TestDestination(r.Context(), p, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": res.OK, "status_code": res.StatusCode,
		"duration_ms": res.DurationMS, "error": res.Error, "response_body": res.Body})
	return nil
}

func (a *API) listEvents(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	q := r.URL.Query()
	page := httpx.ParsePage(q, 50)
	list, more, err := a.Svc.ListEvents(r.Context(), p, httpx.ParseEventFilter(q), page)
	if err != nil {
		return err
	}
	out := make([]eventJSON, len(list))
	for i, e := range list {
		out[i] = toEvent(e)
	}
	httpx.WriteJSON(w, http.StatusOK, listJSON[eventJSON]{Data: out, HasMore: more, Limit: page.Limit, Offset: page.Offset})
	return nil
}

func (a *API) getEvent(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	ev, err := a.Svc.Event(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	out := toEvent(ev)
	out.Headers = ev.Headers
	var body string
	if utf8.Valid(ev.Body) {
		body = string(ev.Body)
	} else {
		body, out.BodyBase64 = base64.StdEncoding.EncodeToString(ev.Body), true
	}
	out.Body = &body
	deliveries, _, err := a.Svc.ListDeliveries(r.Context(), p, service.DeliveryFilter{EventID: ev.ID}, service.Page{Limit: 200})
	if err != nil {
		return err
	}
	ds := make([]deliveryJSON, len(deliveries))
	for i, d := range deliveries {
		ds[i] = toDelivery(d)
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		eventJSON
		Deliveries []deliveryJSON `json:"deliveries"`
	}{out, ds})
	return nil
}

type replayInput struct {
	DestinationID int64  `json:"destination_id"`
	Reason        string `json:"reason"`
}

func (a *API) replayEvent(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	var in replayInput
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.DestinationID == 0 {
		return domain.Invalid("destination_id", "is required")
	}
	d, err := a.Svc.ReplayEvent(r.Context(), p, r.PathValue("id"), in.DestinationID, in.Reason)
	if err != nil {
		return err
	}
	a.wake()
	httpx.WriteJSON(w, http.StatusAccepted, toDelivery(d))
	return nil
}

func (a *API) listDeliveries(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	q := r.URL.Query()
	page := httpx.ParsePage(q, 50)
	list, more, err := a.Svc.ListDeliveries(r.Context(), p, httpx.ParseDeliveryFilter(q), page)
	if err != nil {
		return err
	}
	out := make([]deliveryJSON, len(list))
	for i, d := range list {
		out[i] = toDelivery(d)
	}
	httpx.WriteJSON(w, http.StatusOK, listJSON[deliveryJSON]{Data: out, HasMore: more, Limit: page.Limit, Offset: page.Offset})
	return nil
}

func (a *API) getDelivery(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	d, err := a.Svc.Delivery(r.Context(), p, r.PathValue("id"))
	if err != nil {
		return err
	}
	atts := make([]attemptJSON, len(d.Attempts))
	for i, at := range d.Attempts {
		atts[i] = toAttempt(at)
	}
	replays := make([]deliveryJSON, len(d.Replays))
	for i, rd := range d.Replays {
		replays[i] = toDelivery(rd)
	}
	var replay any
	if d.Replay != nil {
		replay = map[string]any{"id": d.Replay.ID, "requested_by": d.Replay.RequestedByEmail, "reason": d.Replay.Reason,
			"created_at": d.Replay.CreatedAt, "original_delivery_id": d.Replay.OriginalDelivery}
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		deliveryJSON
		Attempts []attemptJSON  `json:"attempts"`
		Replay   any            `json:"replay,omitempty"`
		Replays  []deliveryJSON `json:"replays"`
	}{toDelivery(d.Delivery), atts, replay, replays})
	return nil
}

func (a *API) replayDelivery(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	var in struct {
		Reason string `json:"reason"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &in); err != nil {
			return err
		}
	}
	d, err := a.Svc.ReplayDelivery(r.Context(), p, r.PathValue("id"), in.Reason)
	if err != nil {
		return err
	}
	a.wake()
	httpx.WriteJSON(w, http.StatusAccepted, toDelivery(d))
	return nil
}

func (a *API) bulkReplay(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	var in struct {
		DeliveryIDs []string `json:"delivery_ids"`
		Filter      *struct {
			SourceID      int64      `json:"source_id"`
			DestinationID int64      `json:"destination_id"`
			From          *time.Time `json:"from"`
			To            *time.Time `json:"to"`
		} `json:"filter"`
		Reason string `json:"reason"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	var res *service.BulkReplayResult
	var err error
	switch {
	case len(in.DeliveryIDs) > 0:
		res, err = a.Svc.ReplayDeliveries(r.Context(), p, in.DeliveryIDs, in.Reason)
	case in.Filter != nil:
		res, err = a.Svc.ReplayFailed(r.Context(), p, service.DeliveryFilter{SourceID: in.Filter.SourceID,
			DestinationID: in.Filter.DestinationID, From: in.Filter.From, To: in.Filter.To}, in.Reason)
	default:
		return domain.Invalid("", "provide delivery_ids or filter")
	}
	if err != nil {
		return err
	}
	a.wake()
	out := make([]deliveryJSON, len(res.Replayed))
	for i, d := range res.Replayed {
		out[i] = toDelivery(d)
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"replayed": out, "skipped": append([]string{}, res.Skipped...)})
	return nil
}

func (a *API) overview(w http.ResponseWriter, r *http.Request, p *domain.Principal) error {
	win := service.WindowByKey(r.URL.Query().Get("window"))
	o, err := a.Svc.Overview(r.Context(), p, win)
	if err != nil {
		return err
	}
	var rate *float64
	if v := o.Stats.SuccessRate(); v >= 0 {
		rate = &v
	}
	buckets := make([]map[string]any, len(o.Activity))
	for i, b := range o.Activity {
		buckets[i] = map[string]any{"start": b.Start, "events": b.Events, "succeeded": b.Succeeded, "failed": b.Failed}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"window": win.Key, "events": o.Stats.Events, "succeeded": o.Stats.Succeeded, "failed": o.Stats.Failed,
		"queued": o.Stats.Pending, "retrying": o.Stats.Retrying, "success_rate": rate,
		"avg_duration_ms": o.Stats.AvgDurationMS, "activity": buckets,
	})
	return nil
}

func (a *API) wake() {
	if a.OnWork != nil {
		a.OnWork()
	}
}
