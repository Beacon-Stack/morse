package provider

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Outcomes a call to a provider is counted under.
const (
	OutcomeOK          = "ok"
	OutcomeNotFound    = "not_found"
	OutcomeThrottled   = "throttled"
	OutcomeBadAccount  = "bad_account"
	OutcomeTimeout     = "timeout"
	OutcomeUnreachable = "unreachable"
	OutcomeCancelled   = "cancelled"
	OutcomeError       = "error"
)

// Outcomes lists every value Outcome returns.
var Outcomes = []string{
	OutcomeOK, OutcomeNotFound, OutcomeThrottled, OutcomeBadAccount,
	OutcomeTimeout, OutcomeUnreachable, OutcomeCancelled, OutcomeError,
}

// Outcome sorts the result of a provider call into one of Outcomes, for
// metrics: an error's text can hold anything, so it is never a label.
func Outcome(err error) string {
	var (
		throttled *ThrottledError
		opErr     *net.OpError
		dnsErr    *net.DNSError
	)
	switch {
	case err == nil:
		return OutcomeOK
	case errors.Is(err, ErrNotFound):
		return OutcomeNotFound
	case errors.As(err, &throttled):
		return OutcomeThrottled
	case errors.Is(err, ErrBadCredentials), errors.Is(err, ErrNotReady):
		return OutcomeBadAccount
	case errors.Is(err, context.Canceled):
		return OutcomeCancelled
	case isTimeout(err):
		return OutcomeTimeout
	case errors.As(err, &opErr), errors.As(err, &dnsErr):
		return OutcomeUnreachable
	}
	return OutcomeError
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

// HTTPMetrics counts the HTTP requests sent to providers. A nil
// *HTTPMetrics is usable and counts nothing.
type HTTPMetrics struct {
	requests *prometheus.CounterVec
	took     *prometheus.HistogramVec
	up       *prometheus.GaugeVec
	last     *prometheus.GaugeVec
}

// NewHTTPMetrics registers the request metrics with reg. Call it once at
// startup, then build each provider's client with Client.
func NewHTTPMetrics(reg prometheus.Registerer) *HTTPMetrics {
	m := &HTTPMetrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "morse_provider_http_requests_total",
			Help: "HTTP requests sent to a subtitle provider, by answer: the status code, or timeout, cancelled or error when none came. Sign-ins and redirects count too.",
		}, []string{"provider", "status"}),
		took: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "morse_provider_http_request_duration_seconds",
			Help:    "How long a subtitle provider took to start answering an HTTP request.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30},
		}, []string{"provider"}),
		up: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "morse_provider_reachable",
			Help: "1 when the latest HTTP request to a subtitle provider got an answer of any kind, 0 when it did not. Missing until the first request.",
		}, []string{"provider"}),
		last: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "morse_provider_last_request_timestamp_seconds",
			Help: "When the latest HTTP request to a subtitle provider ended, in Unix time. Missing until the first request.",
		}, []string{"provider"}),
	}
	reg.MustRegister(m.requests, m.took, m.up, m.last)
	return m
}

// Client is NewHTTPClient with its requests counted for the named
// provider. It refuses the same addresses.
func (m *HTTPMetrics) Client(name string) *http.Client {
	c := NewHTTPClient()
	c.Transport = m.Wrap(name, c.Transport)
	return c
}

// Wrap counts the requests that pass through next. name becomes a label,
// so it must be a provider's fixed name.
func (m *HTTPMetrics) Wrap(name string, next http.RoundTripper) http.RoundTripper {
	if m == nil {
		return next
	}
	return &countingTransport{name: name, next: next, m: m}
}

type countingTransport struct {
	name string
	next http.RoundTripper
	m    *HTTPMetrics
}

func (t *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := t.next.RoundTrip(r)
	if err != nil && errors.Is(err, context.Canceled) {
		// Given up by Morse: says nothing about the provider.
		t.m.requests.WithLabelValues(t.name, OutcomeCancelled).Inc()
		return resp, err
	}
	up := 1.0
	var status string
	switch {
	case err == nil:
		status = strconv.Itoa(resp.StatusCode)
	case isTimeout(err):
		up, status = 0, OutcomeTimeout
	default:
		up, status = 0, OutcomeError
	}
	t.m.requests.WithLabelValues(t.name, status).Inc()
	t.m.took.WithLabelValues(t.name).Observe(time.Since(start).Seconds())
	t.m.up.WithLabelValues(t.name).Set(up)
	t.m.last.WithLabelValues(t.name).Set(float64(time.Now().Unix()))
	return resp, err
}
