package wanted

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// How a search for one wanted language ended, as counted by metrics.
const (
	resultDownloaded     = "downloaded"
	resultNoneFound      = "none_found"
	resultBelowThreshold = "below_threshold"
	resultDownloadFailed = "download_failed"
	resultNameTaken      = "name_taken"
	resultUnavailable    = "providers_unavailable"
	resultUnsupported    = "unsupported"
	resultFileUnusable   = "file_unusable"
)

// workerMetrics counts the queue's work; nil until Instrument.
type workerMetrics struct {
	passes   *prometheus.CounterVec
	passTook prometheus.Histogram
	running  prometheus.Gauge
	lastPass prometheus.Gauge
	rebuilds *prometheus.CounterVec
	videos   prometheus.Counter
	results  *prometheus.CounterVec
}

// Instrument counts the queue's passes and how its searches end as
// metrics. Call it once, before Run.
func (w *Worker) Instrument(reg prometheus.Registerer) {
	m := &workerMetrics{
		passes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "morse_queue_passes_total",
			Help: "Times the wanted queue was gone through, by outcome: ok, or failed when the queue could not be read or rebuilt. One runs at least every minute.",
		}, []string{"outcome"}),
		passTook: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "morse_queue_pass_duration_seconds",
			Help:    "How long going through the wanted queue took; most passes find nothing due.",
			Buckets: []float64{0.01, 0.1, 1, 5, 15, 30, 60, 120, 300, 600, 1800},
		}),
		running: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "morse_queue_running",
			Help: "1 while the wanted queue is being gone through.",
		}),
		lastPass: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "morse_queue_last_pass_timestamp_seconds",
			Help: "When the wanted queue was last gone through to the end, in Unix time; 0 before the first time.",
		}),
		rebuilds: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "morse_queue_rebuilds_total",
			Help: "Times every video's wanted list was rebuilt after a language profile changed, by outcome (ok, failed).",
		}, []string{"outcome"}),
		videos: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "morse_queue_videos_processed_total",
			Help: "Videos the wanted queue took up.",
		}),
		results: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "morse_queue_searches_total",
			Help: "Searches the wanted queue finished, one per missing language, by how they ended: downloaded, none_found, below_threshold, download_failed, name_taken, providers_unavailable, unsupported, file_unusable.",
		}, []string{"outcome"}),
	}
	for _, outcome := range []string{"ok", "failed"} {
		m.passes.WithLabelValues(outcome)
		m.rebuilds.WithLabelValues(outcome)
	}
	for _, outcome := range []string{
		resultDownloaded, resultNoneFound, resultBelowThreshold, resultDownloadFailed,
		resultNameTaken, resultUnavailable, resultUnsupported, resultFileUnusable,
	} {
		m.results.WithLabelValues(outcome)
	}
	reg.MustRegister(m.passes, m.passTook, m.running, m.lastPass, m.rebuilds, m.videos, m.results)
	w.metrics = m
}

func (m *workerMetrics) passStarted() {
	if m != nil {
		m.running.Set(1)
	}
}

func (m *workerMetrics) passEnded(ctx context.Context, start time.Time, videos int, err error) {
	if m == nil {
		return
	}
	m.running.Set(0)
	m.videos.Add(float64(videos))
	if ctx.Err() != nil {
		return // cut short by shutdown
	}
	m.passes.WithLabelValues(okOrFailed(err)).Inc()
	m.passTook.Observe(time.Since(start).Seconds())
	m.lastPass.Set(float64(time.Now().Unix()))
}

func (m *workerMetrics) rebuilt(ctx context.Context, err error) {
	if m != nil && ctx.Err() == nil {
		m.rebuilds.WithLabelValues(okOrFailed(err)).Inc()
	}
}

func (m *workerMetrics) searched(ctx context.Context, result string) {
	if m != nil && ctx.Err() == nil {
		m.results.WithLabelValues(result).Inc()
	}
}

func okOrFailed(err error) string {
	if err != nil {
		return "failed"
	}
	return "ok"
}
