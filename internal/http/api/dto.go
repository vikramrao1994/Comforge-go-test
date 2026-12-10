package api

import (
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/service"
)

// The JSON shapes documented in api/openapi.yaml. Secrets and header values
// are never included except the one-time plaintext secret on create/rotate.

type sourceJSON struct {
	ID                int64      `json:"id"`
	Name              string     `json:"name"`
	Description       string     `json:"description"`
	Enabled           bool       `json:"enabled"`
	IngestURL         string     `json:"ingest_url"`
	SignatureMode     string     `json:"signature_mode"`
	SignatureHeader   string     `json:"signature_header"`
	IdempotencyHeader string     `json:"idempotency_header"`
	SecretHint        string     `json:"secret_hint"`
	SecretRotatedAt   time.Time  `json:"secret_rotated_at"`
	PreviousSecretExp *time.Time `json:"previous_secret_expires_at,omitempty"`
	DestinationIDs    []int64    `json:"destination_ids"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	Events24h         *int       `json:"events_24h,omitempty"`
	LastEventAt       *time.Time `json:"last_event_at,omitempty"`
	SigningSecret     string     `json:"signing_secret,omitempty"`
}

func toSource(svc *service.Service, s *domain.Source) sourceJSON {
	return sourceJSON{
		ID: s.ID, Name: s.Name, Description: s.Description, Enabled: s.Enabled, IngestURL: svc.IngestURL(s),
		SignatureMode: string(s.SignatureMode), SignatureHeader: s.SignatureHeader, IdempotencyHeader: s.IdempotencyHeader,
		SecretHint: s.SecretHint, SecretRotatedAt: s.SecretRotatedAt, PreviousSecretExp: s.PreviousSecretExpiresAt,
		DestinationIDs: nonNil(s.DestinationIDs), CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
	}
}

type sourceInputJSON struct {
	Name              string  `json:"name"`
	Description       string  `json:"description"`
	Enabled           *bool   `json:"enabled"`
	SignatureMode     string  `json:"signature_mode"`
	SignatureHeader   string  `json:"signature_header"`
	IdempotencyHeader string  `json:"idempotency_header"`
	DestinationIDs    []int64 `json:"destination_ids"`
}

func (in sourceInputJSON) toDomain() domain.SourceInput {
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	return domain.SourceInput{
		Name: in.Name, Description: in.Description, Enabled: enabled, SignatureMode: domain.SignatureMode(in.SignatureMode),
		SignatureHeader: in.SignatureHeader, IdempotencyHeader: in.IdempotencyHeader, DestinationIDs: in.DestinationIDs,
	}
}

type retryJSON struct {
	MaxAttempts           int `json:"max_attempts"`
	InitialBackoffSeconds int `json:"initial_backoff_seconds"`
	MaxBackoffSeconds     int `json:"max_backoff_seconds"`
}

type statsJSON struct {
	Window        string     `json:"window"`
	Succeeded     int        `json:"succeeded"`
	Failed        int        `json:"failed"`
	Queued        int        `json:"queued"`
	SuccessRate   *float64   `json:"success_rate"`
	AvgDurationMS float64    `json:"avg_duration_ms"`
	P95DurationMS float64    `json:"p95_duration_ms"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastFailureAt *time.Time `json:"last_failure_at"`
}

type destinationJSON struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	URL            string     `json:"url"`
	Description    string     `json:"description"`
	Enabled        bool       `json:"enabled"`
	TimeoutSeconds int        `json:"timeout_seconds"`
	Retry          retryJSON  `json:"retry"`
	MaxInFlight    int        `json:"max_in_flight"`
	HeaderNames    []string   `json:"header_names"`
	SecretHint     string     `json:"secret_hint"`
	SourceIDs      []int64    `json:"source_ids"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	Stats          *statsJSON `json:"stats,omitempty"`
	SigningSecret  string     `json:"signing_secret,omitempty"`
}

func toDestination(d *domain.Destination) destinationJSON {
	return destinationJSON{
		ID: d.ID, Name: d.Name, URL: d.URL, Description: d.Description, Enabled: d.Enabled,
		TimeoutSeconds: int(d.Timeout / time.Second),
		Retry: retryJSON{MaxAttempts: d.Retry.MaxAttempts, InitialBackoffSeconds: int(d.Retry.InitialBackoff / time.Second),
			MaxBackoffSeconds: int(d.Retry.MaxBackoff / time.Second)},
		MaxInFlight: d.MaxInFlight, HeaderNames: nonNilS(d.HeaderNames), SecretHint: d.SecretHint,
		SourceIDs: nonNil(d.SourceIDs), CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
}

func toDestinationSummary(d *service.DestinationSummary) destinationJSON {
	out := toDestination(d.Destination)
	st := d.Stats
	sj := &statsJSON{Window: "7d", Succeeded: st.Succeeded, Failed: st.Failed, Queued: st.Queued,
		AvgDurationMS: st.AvgDurationMS, P95DurationMS: st.P95DurationMS, LastSuccessAt: st.LastSuccessAt, LastFailureAt: st.LastFailureAt}
	if r := st.SuccessRate(); r >= 0 {
		sj.SuccessRate = &r
	}
	out.Stats = sj
	return out
}

type destinationInputJSON struct {
	Name           string          `json:"name"`
	URL            string          `json:"url"`
	Description    string          `json:"description"`
	Enabled        *bool           `json:"enabled"`
	TimeoutSeconds int             `json:"timeout_seconds"`
	Retry          *retryJSON      `json:"retry"`
	MaxInFlight    int             `json:"max_in_flight"`
	Headers        []domain.Header `json:"headers"`
	SourceIDs      []int64         `json:"source_ids"`
}

func (in destinationInputJSON) toDomain() domain.DestinationInput {
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	out := domain.DestinationInput{
		Name: in.Name, URL: in.URL, Description: in.Description, Enabled: enabled,
		Timeout: time.Duration(in.TimeoutSeconds) * time.Second, MaxInFlight: in.MaxInFlight,
		Headers: in.Headers, SourceIDs: in.SourceIDs,
	}
	if in.Retry != nil {
		out.Retry = domain.RetryPolicy{MaxAttempts: in.Retry.MaxAttempts,
			InitialBackoff: time.Duration(in.Retry.InitialBackoffSeconds) * time.Second,
			MaxBackoff:     time.Duration(in.Retry.MaxBackoffSeconds) * time.Second}
	}
	return out
}

type eventJSON struct {
	ID             string            `json:"id"`
	SourceID       int64             `json:"source_id"`
	SourceName     string            `json:"source_name"`
	IdempotencyKey string            `json:"idempotency_key,omitempty"`
	Method         string            `json:"method"`
	ContentType    string            `json:"content_type"`
	BodySize       int               `json:"body_size"`
	ReceivedAt     time.Time         `json:"received_at"`
	DeliveryCount  int               `json:"delivery_count"`
	FailedCount    int               `json:"failed_count"`
	Headers        map[string]string `json:"headers,omitempty"`
	Body           *string           `json:"body,omitempty"`
	BodyBase64     bool              `json:"body_base64,omitempty"`
}

func toEvent(e *domain.Event) eventJSON {
	return eventJSON{ID: e.ID, SourceID: e.SourceID, SourceName: e.SourceName, IdempotencyKey: e.IdempotencyKey,
		Method: e.Method, ContentType: e.ContentType, BodySize: e.BodySize, ReceivedAt: e.ReceivedAt,
		DeliveryCount: e.DeliveryCount, FailedCount: e.FailedCount}
}

type deliveryJSON struct {
	ID              string     `json:"id"`
	EventID         string     `json:"event_id"`
	SourceID        int64      `json:"source_id"`
	SourceName      string     `json:"source_name"`
	DestinationID   int64      `json:"destination_id"`
	DestinationName string     `json:"destination_name"`
	Status          string     `json:"status"`
	AttemptCount    int        `json:"attempt_count"`
	MaxAttempts     int        `json:"max_attempts"`
	NextAttemptAt   *time.Time `json:"next_attempt_at"`
	LastStatusCode  *int       `json:"last_status_code"`
	LastError       string     `json:"last_error,omitempty"`
	LastDurationMS  *int       `json:"last_duration_ms"`
	IsReplay        bool       `json:"is_replay"`
	ReplayOf        string     `json:"replay_of,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	CompletedAt     *time.Time `json:"completed_at"`
}

func toDelivery(d *domain.Delivery) deliveryJSON {
	return deliveryJSON{ID: d.ID, EventID: d.EventID, SourceID: d.SourceID, SourceName: d.SourceName,
		DestinationID: d.DestinationID, DestinationName: d.DestinationName, Status: string(d.Status),
		AttemptCount: d.AttemptCount, MaxAttempts: d.MaxAttempts, NextAttemptAt: d.NextAttemptAt,
		LastStatusCode: d.LastStatusCode, LastError: d.LastError, LastDurationMS: d.LastDurationMS,
		IsReplay: d.IsReplay(), ReplayOf: d.ReplayOf, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt, CompletedAt: d.CompletedAt}
}

type attemptJSON struct {
	Number          int               `json:"number"`
	StartedAt       time.Time         `json:"started_at"`
	DurationMS      int               `json:"duration_ms"`
	StatusCode      *int              `json:"status_code"`
	Error           string            `json:"error,omitempty"`
	Retryable       bool              `json:"retryable"`
	ResponseHeaders map[string]string `json:"response_headers,omitempty"`
	ResponseBody    string            `json:"response_body,omitempty"`
}

func toAttempt(a *domain.Attempt) attemptJSON {
	return attemptJSON{Number: a.Number, StartedAt: a.StartedAt, DurationMS: a.DurationMS, StatusCode: a.StatusCode,
		Error: a.Error, Retryable: a.Retryable, ResponseHeaders: a.ResponseHeader, ResponseBody: a.ResponseBody}
}

type listJSON[T any] struct {
	Data    []T  `json:"data"`
	HasMore bool `json:"has_more"`
	Limit   int  `json:"limit,omitempty"`
	Offset  int  `json:"offset,omitempty"`
}

func nonNil(s []int64) []int64 {
	if s == nil {
		return []int64{}
	}
	return s
}

func nonNilS(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
