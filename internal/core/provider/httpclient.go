package provider

import (
	"bytes"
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

// Call is one request to a provider.
type Call struct {
	// Method defaults to GET.
	Method string
	// Path starts with "/" and is already escaped; it is appended to the
	// client's base URL.
	Path string
	// URL, when set, is requested instead of base URL + Path. It is for
	// links a provider hands back, such as a download address.
	URL string
	// Header is added to the request. A User-Agent here replaces Morse's.
	Header http.Header
	// Body is sent as is.
	Body []byte
	// MaxBytes caps the response body; zero means MaxJSONBytes.
	MaxBytes int64
}

// Reply is a provider's answer to a Call, whatever its status.
type Reply struct {
	Status int
	Header http.Header
	Body   []byte
}

// Do sends one request and returns the answer without judging its status,
// for providers whose error answers carry meaning. It refuses to send
// while the provider is throttled and keeps to the request rate.
func (c *Client) Do(ctx context.Context, call Call) (*Reply, error) {
	c.mu.Lock()
	until, reason := c.throttledUntil, c.throttleReason
	c.mu.Unlock()
	if c.now().Before(until) {
		return nil, &ThrottledError{Provider: c.name, Until: until, Reason: reason}
	}

	if err := c.limiter.Wait(ctx); err != nil {
		return nil, err
	}

	method := call.Method
	if method == "" {
		method = http.MethodGet
	}
	target := call.URL
	if target == "" {
		target = c.baseURL + call.Path
	}
	var body io.Reader
	if call.Body != nil {
		body = bytes.NewReader(call.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("%s: building request: %w", c.name, err)
	}
	req.Header.Set("User-Agent", UserAgent())
	for k, vs := range call.Header {
		req.Header[k] = vs
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// url.Error repeats the whole request URL; the cause is enough
		// and keeps search terms out of error messages and logs.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("%s: %w", c.name, err)
	}
	defer resp.Body.Close()

	maxBytes := call.MaxBytes
	if maxBytes <= 0 {
		maxBytes = MaxJSONBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: reading response: %w", c.name, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s: response is larger than %d bytes", c.name, maxBytes)
	}
	return &Reply{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
}

// ThrottleUntil stops requests to the provider until the given time, for
// back-offs only the provider's own code can read (a daily quota, say).
func (c *Client) ThrottleUntil(until time.Time, reason string) *ThrottledError {
	return c.throttle(until.Sub(c.now()), reason)
}

// ThrottleFor is ThrottleUntil for a 429 or 503 answer: it waits as long
// as the Retry-After header says, or DefaultThrottle without one.
func (c *Client) ThrottleFor(h http.Header, reason string) *ThrottledError {
	return c.throttle(retryAfter(h, c.now()), reason)
}

// Get requests path (which starts with "/" and is already escaped) and
// returns the body, capped at maxBytes. 404 is ErrNotFound; 429 and 423
// throttle the provider and return a *ThrottledError.
func (c *Client) Get(ctx context.Context, path string, accept string, maxBytes int64) ([]byte, http.Header, error) {
	call := Call{Path: path, MaxBytes: maxBytes}
	if accept != "" {
		call.Header = http.Header{"Accept": {accept}}
	}
	r, err := c.Do(ctx, call)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case r.Status == http.StatusNotFound:
		return nil, nil, ErrNotFound
	case r.Status == http.StatusTooManyRequests:
		return nil, nil, c.throttle(retryAfter(r.Header, c.now()), "rate limit")
	case r.Status == http.StatusLocked:
		// Gestdown answers 423 while it refreshes a show from upstream.
		return nil, nil, c.throttle(time.Minute, "busy")
	case r.Status == http.StatusServiceUnavailable:
		return nil, nil, c.throttle(retryAfter(r.Header, c.now()), "unavailable")
	case r.Status < 200 || r.Status > 299:
		return nil, nil, &StatusError{Provider: c.name, Status: r.Status}
	}
	return r.Body, r.Header, nil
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
