package metrics

import (
	"context"
	"strings"
	"testing"
)

func TestExposition(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounter("t_total", "help", "kind")
	c.Inc("a")
	c.Add(2, "a")
	c.Inc(`q"uote`)
	g := r.NewGauge("t_gauge", "help")
	g.Set(5)
	g.Add(-2)
	h := r.NewHistogram("t_seconds", "help", []float64{0.1, 1}, "r")
	h.Observe(0.05, "x")
	h.Observe(0.5, "x")
	h.Observe(5, "x")
	r.NewGaugeFunc("t_depth", "help", "status", func(context.Context) (map[string]float64, error) {
		return map[string]float64{"pending": 3}, nil
	})
	var sb strings.Builder
	r.Write(context.Background(), &sb)
	out := sb.String()
	for _, want := range []string{
		"# TYPE t_total counter", `t_total{kind="a"} 3`, `t_total{kind="q\"uote"} 1`,
		"# TYPE t_gauge gauge", "t_gauge 3",
		`t_seconds_bucket{r="x",le="0.1"} 1`, `t_seconds_bucket{r="x",le="1"} 2`, `t_seconds_bucket{r="x",le="+Inf"} 3`, `t_seconds_count{r="x"} 3`,
		`t_depth{status="pending"} 3`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
