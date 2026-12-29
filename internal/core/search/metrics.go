package search

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/beacon-stack/morse/internal/core/provider"
)

// serviceMetrics counts provider calls; nil until Instrument.
type serviceMetrics struct {
	searches     *prometheus.CounterVec
	searchTook   *prometheus.HistogramVec
	results      *prometheus.CounterVec
	downloads    *prometheus.CounterVec
	downloadTook *prometheus.HistogramVec
}

// Instrument counts searches and downloads per provider as metrics, both
// the wanted queue's and those asked for through the API. Call it once at
// startup, before the first search.
func (s *Service) Instrument(reg prometheus.Registerer) {
	// The wait for Morse's own request rate is part of both durations.
	buckets := []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30, 60}
	const outcomes = "ok, not_found, throttled (asked to wait, or still waiting), bad_account, timeout, unreachable, cancelled, error"
	m := &serviceMetrics{
		searches: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "morse_provider_searches_total",
			Help: "Searches of a subtitle provider, one per language, by outcome: " + outcomes + ".",
		}, []string{"provider", "outcome"}),
		searchTook: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "morse_provider_search_duration_seconds",
			Help:    "How long a search of a subtitle provider took, for one language.",
			Buckets: buckets,
		}, []string{"provider"}),
		results: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "morse_provider_search_results_total",
			Help: "Subtitles a provider returned in answer to searches.",
		}, []string{"provider"}),
		downloads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "morse_provider_downloads_total",
			Help: "Subtitle downloads from a provider, by outcome: " + outcomes + ".",
		}, []string{"provider", "outcome"}),
		downloadTook: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "morse_provider_download_duration_seconds",
			Help:    "How long a subtitle download from a provider took.",
			Buckets: buckets,
		}, []string{"provider"}),
	}
	// Present from the start, so "no failures yet" reads as 0.
	for _, p := range s.providers {
		for _, outcome := range provider.Outcomes {
			m.searches.WithLabelValues(p.Name(), outcome)
			m.downloads.WithLabelValues(p.Name(), outcome)
		}
		m.results.WithLabelValues(p.Name())
	}
	reg.MustRegister(m.searches, m.searchTook, m.results, m.downloads, m.downloadTook)
	s.metrics = m
}

func (m *serviceMetrics) searched(name string, start time.Time, found int, err error) {
	if m == nil {
		return
	}
	m.searches.WithLabelValues(name, provider.Outcome(err)).Inc()
	m.searchTook.WithLabelValues(name).Observe(time.Since(start).Seconds())
	m.results.WithLabelValues(name).Add(float64(found))
}

func (m *serviceMetrics) downloaded(name string, start time.Time, err error) {
	if m == nil {
		return
	}
	m.downloads.WithLabelValues(name, provider.Outcome(err)).Inc()
	m.downloadTook.WithLabelValues(name).Observe(time.Since(start).Seconds())
}
