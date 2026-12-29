// Package events is an in-process publish/subscribe bus.
package events

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Type identifies what happened.
type Type string

const (
	// TypeSubtitleDownloaded fires after a subtitle file is written to disk.
	TypeSubtitleDownloaded Type = "subtitle_downloaded"
	// TypeSubtitleSearchFailed fires when a search finds nothing usable.
	TypeSubtitleSearchFailed Type = "subtitle_search_failed"
	// TypeMediaUpdated fires when a tracked media item changes.
	TypeMediaUpdated Type = "media_updated"
	// TypeProviderThrottled fires when a provider is paused after an
	// error, a rate limit or an exhausted quota.
	TypeProviderThrottled Type = "provider_throttled"
	// TypeHealthUpdate carries a health status change.
	TypeHealthUpdate Type = "health_update"
)

// Event carries the context of something that happened.
type Event struct {
	Type      Type           `json:"type"`
	Timestamp time.Time      `json:"timestamp"`
	MediaID   string         `json:"media_id,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// Handler is a function that receives events.
type Handler func(ctx context.Context, e Event)

// Bus is a simple in-process publish/subscribe event bus.
type Bus struct {
	mu       sync.RWMutex
	handlers []Handler
	logger   *slog.Logger
	// published counts events; nil until Instrument.
	published *prometheus.CounterVec
}

// New creates a new Bus.
func New(logger *slog.Logger) *Bus {
	return &Bus{logger: logger}
}

// Instrument counts published events by type as a metric. Call it once at
// startup, before anything is published.
func (b *Bus) Instrument(reg prometheus.Registerer) {
	b.published = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "morse_events_total",
		Help: "Events sent to live-update listeners, by type.",
	}, []string{"type"})
	for _, t := range []Type{TypeSubtitleDownloaded, TypeSubtitleSearchFailed, TypeMediaUpdated} {
		b.published.WithLabelValues(string(t))
	}
	reg.MustRegister(b.published)
}

// Subscribe registers a handler to receive all future events.
func (b *Bus) Subscribe(h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers = append(b.handlers, h)
}

// Publish sends an event to all registered handlers asynchronously.
func (b *Bus) Publish(ctx context.Context, e Event) {
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}

	if b.published != nil {
		b.published.WithLabelValues(string(e.Type)).Inc()
	}

	handlerCtx := context.WithoutCancel(ctx)

	b.mu.RLock()
	handlers := make([]Handler, len(b.handlers))
	copy(handlers, b.handlers)
	b.mu.RUnlock()

	for _, h := range handlers {
		h := h
		go func() {
			defer func() {
				if r := recover(); r != nil {
					b.logger.Error("event handler panicked",
						"event_type", e.Type,
						"panic", r,
					)
				}
			}()
			h(handlerCtx, e)
		}()
	}
}
