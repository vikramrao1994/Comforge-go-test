package httpx

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/domain"
	"github.com/vikramrao1994/hookrelay/internal/service"
)

// ParseInt64 parses a positive id, returning 0 when absent or invalid.
func ParseInt64(s string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// parseTime accepts RFC 3339 timestamps or YYYY-MM-DD dates. For dates,
// endOfDay moves to the start of the following day (an exclusive bound).
func parseTime(s string, endOfDay bool) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return &t
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		if endOfDay {
			t = t.Add(24 * time.Hour)
		}
		return &t
	}
	return nil
}

// ParsePage reads limit and offset (or page) query parameters.
func ParsePage(q url.Values, defLimit int) service.Page {
	p := service.Page{Limit: defLimit}
	if n, err := strconv.Atoi(q.Get("limit")); err == nil && n > 0 && n <= 200 {
		p.Limit = n
	}
	if n, err := strconv.Atoi(q.Get("offset")); err == nil && n >= 0 {
		p.Offset = n
	} else if n, err := strconv.Atoi(q.Get("page")); err == nil && n > 1 {
		p.Offset = (n - 1) * p.Limit
	}
	return p
}

// ParseEventFilter reads event filters from the query string.
func ParseEventFilter(q url.Values) service.EventFilter {
	f := service.EventFilter{
		SourceID:      ParseInt64(q.Get("source")),
		DestinationID: ParseInt64(q.Get("destination")),
		From:          parseTime(q.Get("from"), false),
		To:            parseTime(q.Get("to"), true),
		Query:         strings.TrimSpace(q.Get("q")),
	}
	if st := domain.DeliveryStatus(q.Get("status")); st.Valid() {
		f.Status = st
	}
	if len(f.Query) > 200 {
		f.Query = f.Query[:200]
	}
	return f
}

// ParseDeliveryFilter reads delivery filters from the query string. status
// may repeat or be comma-separated.
func ParseDeliveryFilter(q url.Values) service.DeliveryFilter {
	f := service.DeliveryFilter{
		SourceID:      ParseInt64(q.Get("source")),
		DestinationID: ParseInt64(q.Get("destination")),
		EventID:       strings.TrimSpace(q.Get("event")),
		From:          parseTime(q.Get("from"), false),
		To:            parseTime(q.Get("to"), true),
		Query:         strings.TrimSpace(q.Get("q")),
		ReplaysOnly:   q.Get("replays") == "1" || q.Get("replays") == "true",
	}
	for _, v := range q["status"] {
		for _, s := range strings.Split(v, ",") {
			if st := domain.DeliveryStatus(strings.TrimSpace(s)); st.Valid() {
				f.Statuses = append(f.Statuses, st)
			}
		}
	}
	if len(f.Query) > 200 {
		f.Query = f.Query[:200]
	}
	return f
}

// IsHTMX reports whether the request was issued by htmx.
func IsHTMX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }
