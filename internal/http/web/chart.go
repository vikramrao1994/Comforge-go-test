package web

import (
	"strconv"
	"time"

	"github.com/vikramrao1994/hookrelay/internal/service"
)

// chart is a server-rendered SVG bar chart: per bucket, an "events" bar and
// a stacked "deliveries" bar (succeeded + failed).
type chart struct {
	Width, Height float64
	PlotTop       float64
	PlotBottom    float64
	Bars          []chartBar
	Grid          []chartGrid
	Labels        []chartLabel
	Max           int
	Empty         bool
}

type chartBar struct {
	X, W                      float64
	EventsY, EventsH          float64
	OkY, OkH                  float64
	FailY, FailH              float64
	Title                     string
	Events, Succeeded, Failed int
}

type chartGrid struct {
	Y     float64
	Label string
}

type chartLabel struct {
	X    float64
	Text string
}

// niceMax rounds n up to 4 × a 1/2/5-series step so the four grid lines
// carry round, evenly spaced labels.
func niceMax(n int) int {
	step := 1
	for step*4 < n {
		switch s := step; {
		case isPow10(s):
			step = s * 2
		case isPow10(s / 2):
			step = s / 2 * 5
		default:
			step = s / 5 * 10
		}
	}
	return step * 4
}

func isPow10(n int) bool {
	for n >= 10 && n%10 == 0 {
		n /= 10
	}
	return n == 1
}

func buildChart(buckets []service.ActivityBucket, w service.Window) chart {
	c := chart{Width: 960, Height: 220, PlotTop: 10, PlotBottom: 190}
	maxV := 0
	for _, b := range buckets {
		maxV = max(maxV, b.Events, b.Succeeded+b.Failed)
	}
	c.Empty = maxV == 0
	c.Max = niceMax(maxV)
	left, right := 44.0, c.Width-8
	plotH := c.PlotBottom - c.PlotTop
	for i := 0; i <= 4; i++ {
		v := c.Max * i / 4
		c.Grid = append(c.Grid, chartGrid{Y: c.PlotBottom - plotH*float64(v)/float64(c.Max), Label: fmtNum(v)})
	}
	n := len(buckets)
	if n == 0 {
		return c
	}
	slot := (right - left) / float64(n)
	bw := slot * 0.36
	labelEvery := max(1, n/8)
	for i, b := range buckets {
		x := left + slot*float64(i) + slot*0.12
		h := func(v int) float64 { return plotH * float64(v) / float64(c.Max) }
		eh, oh, fh := h(b.Events), h(b.Succeeded), h(b.Failed)
		bar := chartBar{
			X: x, W: bw, Events: b.Events, Succeeded: b.Succeeded, Failed: b.Failed,
			EventsY: c.PlotBottom - eh, EventsH: eh,
			OkY: c.PlotBottom - oh, OkH: oh,
			FailY: c.PlotBottom - oh - fh, FailH: fh,
		}
		bar.Title = bucketLabel(b.Start, w) + ": " + strconv.Itoa(b.Events) + " events, " +
			strconv.Itoa(b.Succeeded) + " delivered, " + strconv.Itoa(b.Failed) + " failed"
		c.Bars = append(c.Bars, bar)
		if i%labelEvery == 0 {
			c.Labels = append(c.Labels, chartLabel{X: x + bw, Text: bucketLabel(b.Start, w)})
		}
	}
	return c
}

func bucketLabel(t time.Time, w service.Window) string {
	t = t.UTC()
	if w.Bucket < 24*time.Hour && w.Span <= 24*time.Hour {
		return t.Format("15:04")
	}
	if w.Bucket < 24*time.Hour {
		return t.Format("Jan 2 15h")
	}
	return t.Format("Jan 2")
}
