// Package ingest serves the public webhook ingestion endpoint:
//
//	POST /in/{token}
//
// It authenticates with source-specific signatures only (never admin
// sessions), enforces size and rate limits, persists the event and its
// scheduled deliveries atomically, and acknowledges without waiting for
// outbound delivery.
package ingest

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/http/httpx"
	"github.com/vikramrao1994/hookrelay/internal/platform/metrics"
	"github.com/vikramrao1994/hookrelay/internal/platform/ratelimit"
	"github.com/vikramrao1994/hookrelay/internal/service"
)

// Handler serves ingestion requests.
type Handler struct {
	Service  *service.Service
	MaxBody  int64
	Limiter  *ratelimit.Limiter // keyed by source token
	Log      *slog.Logger
	Requests *metrics.CounterVec // result
	OnAccept func()              // wakes local workers (optional)
}

// Response is the acknowledgment body.
type Response struct {
	EventID    string `json:"event_id"`
	Duplicate  bool   `json:"duplicate"`
	Deliveries int    `json:"deliveries"`
}

type errBody struct {
	Error     string `json:"error"`
	RequestID string `json:"request_id"`
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, status int, result, msg string) {
	h.Requests.Inc(result)
	httpx.WriteJSON(w, status, errBody{Error: msg, RequestID: httpx.RequestID(r.Context())})
}

// ServeHTTP handles POST/PUT /in/{token}.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	log := httpx.Logger(r.Context(), h.Log)
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		w.Header().Set("Allow", "POST, PUT")
		h.fail(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}
	if len(token) < 16 || len(token) > 64 {
		h.fail(w, r, http.StatusNotFound, "unknown_source", "unknown source")
		return
	}
	if ok, wait := h.Limiter.Allow(token); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		h.fail(w, r, http.StatusTooManyRequests, "rate_limited", "rate limit exceeded")
		return
	}
	if r.ContentLength > h.MaxBody {
		h.fail(w, r, http.StatusRequestEntityTooLarge, "too_large", "payload exceeds "+strconv.FormatInt(h.MaxBody, 10)+" bytes")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.MaxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			h.fail(w, r, http.StatusRequestEntityTooLarge, "too_large", "payload exceeds "+strconv.FormatInt(h.MaxBody, 10)+" bytes")
			return
		}
		h.fail(w, r, http.StatusBadRequest, "bad_request", "could not read request body")
		return
	}

	out, err := h.Service.Ingest(r.Context(), service.IngestRequest{
		Token: token, Method: r.Method, Header: r.Header, Body: body, RemoteAddr: httpx.ClientIP(r.Context()),
	})
	var ve *domain.ValidationError
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrNotFound):
		h.fail(w, r, http.StatusNotFound, "unknown_source", "unknown source")
		return
	case errors.Is(err, service.ErrSourceDisabled):
		h.fail(w, r, http.StatusForbidden, "source_disabled", "source is disabled")
		return
	case errors.Is(err, service.ErrBadSignature):
		log.Info("rejected webhook with invalid signature", "reason", errors.Unwrap(err))
		h.fail(w, r, http.StatusUnauthorized, "bad_signature", "signature verification failed")
		return
	case errors.As(err, &ve):
		h.fail(w, r, http.StatusBadRequest, "invalid", ve.Error())
		return
	default:
		log.Error("persisting webhook failed", "error", err)
		h.fail(w, r, http.StatusServiceUnavailable, "error", "temporarily unable to accept webhooks; retry later")
		return
	}

	status := http.StatusAccepted
	if out.Duplicate {
		status = http.StatusOK
		h.Requests.Inc("duplicate")
	} else {
		h.Requests.Inc("accepted")
		if h.OnAccept != nil && out.Deliveries > 0 {
			h.OnAccept()
		}
	}
	log.Info("webhook received", "event_id", out.EventID, "source_id", out.SourceID, "duplicate", out.Duplicate,
		"deliveries", out.Deliveries, "bytes", len(body))
	w.Header().Set("X-HookRelay-Event-Id", out.EventID)
	httpx.WriteJSON(w, status, Response{EventID: out.EventID, Duplicate: out.Duplicate, Deliveries: out.Deliveries})
}
