package mediaprobe

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// proberMetrics counts ffprobe runs; nil until Instrument.
type proberMetrics struct {
	runs *prometheus.CounterVec
	took prometheus.Histogram
}

// Instrument counts ffprobe runs as metrics. Call it once at startup,
// before the first probe.
func (p *Prober) Instrument(reg prometheus.Registerer) {
	m := &proberMetrics{
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "morse_ffprobe_runs_total",
			Help: "Videos read with ffprobe to find the subtitle tracks inside them, by outcome (ok, timeout, cancelled, failed).",
		}, []string{"outcome"}),
		took: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "morse_ffprobe_duration_seconds",
			Help:    "How long reading a video with ffprobe took.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30},
		}),
	}
	for _, outcome := range []string{"ok", "timeout", "cancelled", "failed"} {
		m.runs.WithLabelValues(outcome)
	}
	reg.MustRegister(m.runs, m.took)
	p.metrics = m
}

// ran records one run. ctx is the one ffprobe ran under: when it ends the
// process is killed, and err says only that.
func (m *proberMetrics) ran(ctx context.Context, start time.Time, err error) {
	if m == nil {
		return
	}
	outcome := "ok"
	switch {
	case err == nil:
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		outcome = "timeout"
	case ctx.Err() != nil:
		outcome = "cancelled"
	default:
		outcome = "failed"
	}
	m.runs.WithLabelValues(outcome).Inc()
	m.took.Observe(time.Since(start).Seconds())
}
