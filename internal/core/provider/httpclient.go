package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/beacon-stack/morse/internal/safedialer"
	"github.com/beacon-stack/morse/internal/version"
)

// Limits on what Morse will read from a provider. A subtitle is tens of
// kilobytes; these stop a broken or hostile server from filling memory.
const (
	MaxJSONBytes     = 4 << 20  // search responses
	MaxDownloadBytes = 16 << 20 // subtitle files and archives
)

// DefaultThrottle is how long a provider is left alone after it answers
// 429 (or similar) without saying how long to wait.
const DefaultThrottle = 10 * time.Minute

// UserAgent identifies Morse to providers. It carries no user or host
// information.
func UserAgent() string {
	return version.DisplayName + "/" + version.Version + " (+https://github.com/beacon-stack/morse)"
}

// NewHTTPClient returns the client providers use for outbound calls. Its
// transport refuses loopback, private and link-local addresses, so a
// provider URL (or a redirect from one) cannot be used to reach services
// on the local network.
func NewHTTPClient() *http.Client {
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: safedialer.Transport(),
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("stopped after 5 redirects")
			}
			return nil
		},
	}
}

// Client is the HTTP helper each provider embeds: one base URL, a polite
// request rate, size-capped reads, and back-off when the provider asks.
type Client struct {
	name    string
	baseURL string
	http    *http.Client
	limiter *rate.Limiter
	now     func() time.Time

	mu             sync.Mutex
	throttledUntil time.Time
	throttleReason string
}

// NewClient builds a Client. baseURL has no trailing slash. interval is
// the minimum spacing between requests; burst is how many may go at once.
func NewClient(name, baseURL string, httpClient *http.Client, interval time.Duration, burst int) *Client {
	if httpClient == nil {
		httpClient = NewHTTPClient()
	}
	return &Client{
		name:    name,
		baseURL: baseURL,
		http:    httpClient,
		limiter: rate.NewLimiter(rate.Every(interval), burst),
		now:     time.Now,
	}
}

// ThrottledUntil reports when the provider may be used again; the zero
// time means it is not throttled.
func (c *Client) ThrottledUntil() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.now().Before(c.throttledUntil) {
		return c.throttledUntil
	}
	return time.Time{}
}

func (c *Client) throttle(d time.Duration, reason string) *ThrottledError {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.throttledUntil = c.now().Add(d)
	c.throttleReason = reason
	return &ThrottledError{Provider: c.name, Until: c.throttledUntil, Reason: reason}
}

// StatusError is an unexpected HTTP status from a provider.
type StatusError struct {
	Provider string
	Status   int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s returned HTTP %d", e.Provider, e.Status)
}

// Get requests path (which starts with "/" and is already escaped) and
// returns the body, capped at maxBytes. 404 is ErrNotFound; 429 and 423
// throttle the provider and return a *ThrottledError.
func (c *Client) Get(ctx context.Context, path string, accept string, maxBytes int64) ([]byte, http.Header, error) {
	c.mu.Lock()
	until, reason := c.throttledUntil, c.throttleReason
	c.mu.Unlock()
	if c.now().Before(until) {
		return nil, nil, &ThrottledError{Provider: c.name, Until: until, Reason: reason}
	}

	if err := c.limiter.Wait(ctx); err != nil {
		return nil, nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: building request: %w", c.name, err)
	}
	req.Header.Set("User-Agent", UserAgent())
	if accept != "" {
		req.Header.Set("Accept", accept)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// url.Error repeats the whole request URL; the cause is enough
		// and keeps search terms out of error messages and logs.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, nil, fmt.Errorf("%s: %w", c.name, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, nil, ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, nil, c.throttle(retryAfter(resp.Header, c.now()), "rate limit")
	case resp.StatusCode == http.StatusLocked:
		// Gestdown answers 423 while it refreshes a show from upstream.
		return nil, nil, c.throttle(time.Minute, "busy")
	case resp.StatusCode == http.StatusServiceUnavailable:
		return nil, nil, c.throttle(retryAfter(resp.Header, c.now()), "unavailable")
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, nil, &StatusError{Provider: c.name, Status: resp.StatusCode}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: reading response: %w", c.name, err)
	}
	if int64(len(body)) > maxBytes {
		return nil, nil, fmt.Errorf("%s: response is larger than %d bytes", c.name, maxBytes)
	}
	return body, resp.Header, nil
}

// GetJSON requests path and decodes the JSON response into out.
func (c *Client) GetJSON(ctx context.Context, path string, out any) error {
	body, _, err := c.Get(ctx, path, "application/json", MaxJSONBytes)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s: unexpected response: %w", c.name, err)
	}
	return nil
}

// retryAfter reads a Retry-After header (seconds or an HTTP date) and
// keeps the result between one minute and one day.
func retryAfter(h http.Header, now time.Time) time.Duration {
	d := DefaultThrottle
	if v := h.Get("Retry-After"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil {
			d = time.Duration(secs) * time.Second
		} else if t, err := http.ParseTime(v); err == nil {
			d = t.Sub(now)
		}
	}
	return min(max(d, time.Minute), 24*time.Hour)
}
