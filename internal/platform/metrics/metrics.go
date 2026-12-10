// Package metrics is a small, dependency-free implementation of the
// Prometheus text exposition format (counters, gauges and histograms with
// labels). It covers what HookRelay needs without pulling in client_golang.
package metrics

import (
	"context"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Registry holds metric families.
type Registry struct {
	mu       sync.Mutex
	families []family
	byName   map[string]family
}

type family interface {
	name() string
	write(ctx context.Context, w io.Writer)
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{byName: map[string]family{}} }

func (r *Registry) add(f family) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.byName[f.name()]; dup {
		panic("metrics: duplicate metric " + f.name())
	}
	r.byName[f.name()] = f
	r.families = append(r.families, f)
}

// Write renders all metrics in Prometheus text format.
func (r *Registry) Write(ctx context.Context, w io.Writer) {
	r.mu.Lock()
	fams := append([]family(nil), r.families...)
	r.mu.Unlock()
	for _, f := range fams {
		f.write(ctx, w)
	}
}

func labelKey(names, values []string) string {
	if len(names) != len(values) {
		panic(fmt.Sprintf("metrics: expected %d label values, got %d", len(names), len(values)))
	}
	return strings.Join(values, "\xff")
}

func formatLabels(names, values []string, extra ...string) string {
	if len(names) == 0 && len(extra) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteByte('{')
	n := 0
	write := func(k, v string) {
		if n > 0 {
			sb.WriteByte(',')
		}
		n++
		sb.WriteString(k)
		sb.WriteString(`="`)
		sb.WriteString(strings.NewReplacer(`\`, `\\`, "\n", `\n`, `"`, `\"`).Replace(v))
		sb.WriteByte('"')
	}
	for i, k := range names {
		write(k, values[i])
	}
	for i := 0; i+1 < len(extra); i += 2 {
		write(extra[i], extra[i+1])
	}
	sb.WriteByte('}')
	return sb.String()
}

func formatFloat(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "+Inf"
	case math.IsInf(f, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

type series struct {
	values []string
	val    float64
}

// CounterVec is a monotonically increasing counter with labels.
type CounterVec struct {
	n, help string
	labels  []string
	mu      sync.Mutex
	series  map[string]*series
}

// NewCounter registers a counter.
func (r *Registry) NewCounter(name, help string, labels ...string) *CounterVec {
	c := &CounterVec{n: name, help: help, labels: labels, series: map[string]*series{}}
	r.add(c)
	return c
}

func (c *CounterVec) name() string { return c.n }

// Add increments the counter by v (v must be >= 0).
func (c *CounterVec) Add(v float64, labelValues ...string) {
	if v < 0 {
		return
	}
	k := labelKey(c.labels, labelValues)
	c.mu.Lock()
	s, ok := c.series[k]
	if !ok {
		s = &series{values: append([]string(nil), labelValues...)}
		c.series[k] = s
	}
	s.val += v
	c.mu.Unlock()
}

// Inc increments the counter by one.
func (c *CounterVec) Inc(labelValues ...string) { c.Add(1, labelValues...) }

func (c *CounterVec) write(_ context.Context, w io.Writer) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n", c.n, c.help, c.n)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range sortedKeys(c.series) {
		s := c.series[k]
		fmt.Fprintf(w, "%s%s %s\n", c.n, formatLabels(c.labels, s.values), formatFloat(s.val))
	}
}

// GaugeVec is a value that can go up and down.
type GaugeVec struct {
	CounterVec
}

// NewGauge registers a gauge.
func (r *Registry) NewGauge(name, help string, labels ...string) *GaugeVec {
	g := &GaugeVec{CounterVec{n: name, help: help, labels: labels, series: map[string]*series{}}}
	r.add(g)
	return g
}

// Set sets the gauge.
func (g *GaugeVec) Set(v float64, labelValues ...string) {
	k := labelKey(g.labels, labelValues)
	g.mu.Lock()
	s, ok := g.series[k]
	if !ok {
		s = &series{values: append([]string(nil), labelValues...)}
		g.series[k] = s
	}
	s.val = v
	g.mu.Unlock()
}

// Add adds v (may be negative).
func (g *GaugeVec) Add(v float64, labelValues ...string) {
	k := labelKey(g.labels, labelValues)
	g.mu.Lock()
	s, ok := g.series[k]
	if !ok {
		s = &series{values: append([]string(nil), labelValues...)}
		g.series[k] = s
	}
	s.val += v
	g.mu.Unlock()
}

func (g *GaugeVec) write(ctx context.Context, w io.Writer) {
	var sb strings.Builder
	g.CounterVec.write(ctx, &sb)
	io.WriteString(w, strings.Replace(sb.String(), " counter\n", " gauge\n", 1))
}

// GaugeFunc computes labelled gauge values at scrape time.
type GaugeFunc struct {
	n, help string
	labels  []string
	fn      func(ctx context.Context) (map[string]float64, error) // key: single label value
}

// NewGaugeFunc registers a gauge whose values are produced by fn at scrape
// time. fn returns values keyed by the value of the single label (or "" when
// label is empty).
func (r *Registry) NewGaugeFunc(name, help, label string, fn func(ctx context.Context) (map[string]float64, error)) {
	g := &GaugeFunc{n: name, help: help, fn: fn}
	if label != "" {
		g.labels = []string{label}
	}
	r.add(g)
}

func (g *GaugeFunc) name() string { return g.n }

func (g *GaugeFunc) write(ctx context.Context, w io.Writer) {
	vals, err := g.fn(ctx)
	if err != nil {
		fmt.Fprintf(w, "# %s unavailable\n", g.n)
		return
	}
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n", g.n, g.help, g.n)
	for _, k := range sortedKeys(vals) {
		if len(g.labels) == 0 {
			fmt.Fprintf(w, "%s %s\n", g.n, formatFloat(vals[k]))
			continue
		}
		fmt.Fprintf(w, "%s%s %s\n", g.n, formatLabels(g.labels, []string{k}), formatFloat(vals[k]))
	}
}

// HistogramVec tracks observations in cumulative buckets.
type HistogramVec struct {
	n, help string
	labels  []string
	buckets []float64
	mu      sync.Mutex
	series  map[string]*hseries
}

type hseries struct {
	values []string
	counts []uint64
	sum    float64
	count  uint64
}

// DefaultLatencyBuckets suit HTTP request durations in seconds.
var DefaultLatencyBuckets = []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// NewHistogram registers a histogram.
func (r *Registry) NewHistogram(name, help string, buckets []float64, labels ...string) *HistogramVec {
	h := &HistogramVec{n: name, help: help, labels: labels, buckets: buckets, series: map[string]*hseries{}}
	r.add(h)
	return h
}

func (h *HistogramVec) name() string { return h.n }

// Observe records v.
func (h *HistogramVec) Observe(v float64, labelValues ...string) {
	k := labelKey(h.labels, labelValues)
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.series[k]
	if !ok {
		s = &hseries{values: append([]string(nil), labelValues...), counts: make([]uint64, len(h.buckets))}
		h.series[k] = s
	}
	for i, b := range h.buckets {
		if v <= b {
			s.counts[i]++
		}
	}
	s.sum += v
	s.count++
}

func (h *HistogramVec) write(_ context.Context, w io.Writer) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s histogram\n", h.n, h.help, h.n)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, k := range sortedKeys(h.series) {
		s := h.series[k]
		for i, b := range h.buckets {
			fmt.Fprintf(w, "%s_bucket%s %d\n", h.n, formatLabels(h.labels, s.values, "le", formatFloat(b)), s.counts[i])
		}
		fmt.Fprintf(w, "%s_bucket%s %d\n", h.n, formatLabels(h.labels, s.values, "le", "+Inf"), s.count)
		fmt.Fprintf(w, "%s_sum%s %s\n", h.n, formatLabels(h.labels, s.values), formatFloat(s.sum))
		fmt.Fprintf(w, "%s_count%s %d\n", h.n, formatLabels(h.labels, s.values), s.count)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
