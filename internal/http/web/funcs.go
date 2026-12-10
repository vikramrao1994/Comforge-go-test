package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vikramrao1994/hookrelay/internal/domain"
)

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

var funcs = template.FuncMap{
	"timeAgo":    timeAgo,
	"fmtTime":    func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") },
	"isoTime":    func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"timePtr":    func(t *time.Time) time.Time { return derefTime(t) },
	"until":      until,
	"pct":        pct,
	"ms":         fmtMS,
	"bytes":      fmtBytes,
	"num":        fmtNum,
	"deref":      func(p *int) int { return derefInt(p) },
	"hasInt":     func(p *int) bool { return p != nil },
	"add":        func(a, b int) int { return a + b },
	"addf":       func(a, b float64) float64 { return a + b },
	"int64ToInt": func(n int64) int { return int(n) },
	"sub":        func(a, b int) int { return a - b },
	"statusLabel": func(s domain.DeliveryStatus) string {
		if s == "" {
			return ""
		}
		return strings.ToUpper(string(s[:1])) + string(s[1:])
	},
	"httpClass": func(code int) string {
		switch {
		case code >= 200 && code < 300:
			return "ok"
		case code >= 400 && code < 500:
			return "warn"
		case code >= 500:
			return "err"
		}
		return "muted"
	},
	"prettyBody": prettyBody,
	"isJSON":     func(b []byte) bool { return json.Valid(b) },
	"truncate": func(s string, n int) string {
		if utf8.RuneCountInString(s) <= n {
			return s
		}
		r := []rune(s)
		return string(r[:n]) + "…"
	},
	"queryWith": queryWith,
	"hasID": func(ids []int64, id int64) bool {
		for _, v := range ids {
			if v == id {
				return true
			}
		}
		return false
	},
	"seconds":  func(d time.Duration) int { return int(d / time.Second) },
	"duration": fmtDuration,
	"schedule": retrySchedule,
	"dict": func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[fmt.Sprint(kv[i])] = kv[i+1]
		}
		return m
	},
	"chart":    buildChart,
	"statuses": func() []domain.DeliveryStatus { return domain.AllStatuses },
	"toString": func(v any) string { return fmt.Sprint(v) },
	"jsonAttr": func(v any) string { b, _ := json.Marshal(v); return string(b) },
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func timeAgo(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < 0:
		return "just now"
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + "s ago"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m ago"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h ago"
	case d < 30*24*time.Hour:
		return strconv.Itoa(int(d.Hours()/24)) + "d ago"
	}
	return t.UTC().Format("2006-01-02")
}

func until(t *time.Time) string {
	if t == nil {
		return ""
	}
	d := time.Until(*t)
	if d <= 0 {
		return "now"
	}
	return "in " + fmtDuration(d)
}

func fmtDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(math.Ceil(d.Seconds()))) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		h := int(d.Hours())
		m := int(d.Minutes()) % 60
		if m == 0 {
			return strconv.Itoa(h) + "h"
		}
		return fmt.Sprintf("%dh %dm", h, m)
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}

func pct(v float64) string {
	if v < 0 {
		return "—"
	}
	if v >= 0.9995 && v < 1 {
		return "99.9%"
	}
	return strconv.FormatFloat(v*100, 'f', 1, 64) + "%"
}

func fmtMS(v any) string {
	var f float64
	switch x := v.(type) {
	case float64:
		f = x
	case int:
		f = float64(x)
	case int64:
		f = float64(x)
	case *int:
		if x == nil {
			return "—"
		}
		f = float64(*x)
	}
	if f >= 1000 {
		return strconv.FormatFloat(f/1000, 'f', 2, 64) + " s"
	}
	return strconv.Itoa(int(math.Round(f))) + " ms"
}

func fmtBytes(n int) string {
	switch {
	case n < 1024:
		return strconv.Itoa(n) + " B"
	case n < 1<<20:
		return strconv.FormatFloat(float64(n)/1024, 'f', 1, 64) + " KB"
	}
	return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
}

func fmtNum(n int) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.Itoa(n)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

func prettyBody(b []byte) string {
	if json.Valid(b) {
		var out bytes.Buffer
		if err := json.Indent(&out, b, "", "  "); err == nil {
			return out.String()
		}
	}
	if !utf8.Valid(b) {
		return fmt.Sprintf("[%d bytes of binary data]", len(b))
	}
	return string(b)
}

// queryWith returns "?query" with key set to value (empty value removes the
// key). "page" is reset whenever another key changes.
func queryWith(q url.Values, kv ...string) string {
	out := url.Values{}
	for k, v := range q {
		out[k] = append([]string(nil), v...)
	}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i] != "page" {
			out.Del("page")
		}
		if kv[i+1] == "" {
			out.Del(kv[i])
		} else {
			out.Set(kv[i], kv[i+1])
		}
	}
	if len(out) == 0 {
		return "?"
	}
	return "?" + out.Encode()
}

// retrySchedule describes delays before each retry (without jitter's random half).
func retrySchedule(p domain.RetryPolicy) string {
	var parts []string
	for n := 2; n <= p.MaxAttempts && n <= 8; n++ {
		d := p.Backoff(n, func() float64 { return 1 })
		parts = append(parts, fmtDuration(d))
	}
	if p.MaxAttempts > 8 {
		parts = append(parts, "…")
	}
	if len(parts) == 0 {
		return "no retries"
	}
	return strings.Join(parts, " → ")
}
