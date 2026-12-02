package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestValidID(t *testing.T) {
	for _, id := range []string{"abc", "3Df15bUM1njyzL2GHv0PaX", "A-b_9", strings.Repeat("a", 64)} {
		if !ValidID(id) {
			t.Errorf("ValidID(%q) = false", id)
		}
	}
	for _, id := range []string{"", "a/b", "..", "a.b", "a?b", "a#b", "a b", "a%2f", "ä", strings.Repeat("a", 65)} {
		if ValidID(id) {
			t.Errorf("ValidID(%q) = true", id)
		}
	}
}

func TestClient_StatusMapping(t *testing.T) {
	status := http.StatusOK
	header := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if header != "" {
			w.Header().Set("Retry-After", header)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	newClient := func() *Client { return NewClient("test", srv.URL, srv.Client(), time.Millisecond, 10) }

	var out struct{ OK bool }
	if err := newClient().GetJSON(context.Background(), "/x", &out); err != nil || !out.OK {
		t.Fatalf("200: %v, %+v", err, out)
	}

	status = http.StatusNotFound
	if err := newClient().GetJSON(context.Background(), "/x", &out); !errors.Is(err, ErrNotFound) {
		t.Errorf("404: err = %v; want ErrNotFound", err)
	}

	status = http.StatusInternalServerError
	var se *StatusError
	if err := newClient().GetJSON(context.Background(), "/x", &out); !errors.As(err, &se) || se.Status != 500 {
		t.Errorf("500: err = %v; want StatusError", err)
	}

	// 429 with Retry-After: the provider is left alone for that long.
	status, header = http.StatusTooManyRequests, "300"
	c := newClient()
	var te *ThrottledError
	err := c.GetJSON(context.Background(), "/x", &out)
	if !errors.As(err, &te) {
		t.Fatalf("429: err = %v; want ThrottledError", err)
	}
	if d := time.Until(te.Until); d < 4*time.Minute || d > 6*time.Minute {
		t.Errorf("throttled for %v; want about 5 minutes from Retry-After", d)
	}
	if c.ThrottledUntil().IsZero() {
		t.Error("ThrottledUntil should be set")
	}
	// Recovery: once the time has passed, requests go out again.
	status, header = http.StatusOK, ""
	c.now = func() time.Time { return time.Now().Add(10 * time.Minute) }
	if err := c.GetJSON(context.Background(), "/x", &out); err != nil {
		t.Errorf("after the back-off: %v", err)
	}
	if !c.ThrottledUntil().IsZero() {
		t.Error("ThrottledUntil should clear once the time has passed")
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h := func(v string) http.Header {
		if v == "" {
			return http.Header{}
		}
		return http.Header{"Retry-After": {v}}
	}
	cases := map[string]time.Duration{
		"":                              DefaultThrottle,
		"120":                           2 * time.Minute,
		"1":                             time.Minute,    // never hammer: at least a minute
		"999999999":                     24 * time.Hour, // never give up for more than a day
		"-5":                            time.Minute,
		"garbage":                       DefaultThrottle,
		"Thu, 01 Jan 2026 12:30:00 GMT": 30 * time.Minute,
	}
	for in, want := range cases {
		if got := retryAfter(h(in), now); got != want {
			t.Errorf("retryAfter(%q) = %v; want %v", in, got, want)
		}
	}
}

func TestClient_SizeCapAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", 2000)))
	}))
	c := NewClient("test", srv.URL, srv.Client(), time.Millisecond, 10)
	if _, _, err := c.Get(context.Background(), "/x", "", 1000); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("oversized body: err = %v; want a size error", err)
	}
	if body, _, err := c.Get(context.Background(), "/x", "", 2000); err != nil || len(body) != 2000 {
		t.Errorf("body exactly at the cap: %d bytes, %v", len(body), err)
	}

	// A connection failure names the provider and the cause, but not the
	// request URL (which carries the search terms).
	srv.Close()
	_, _, err := c.Get(context.Background(), "/search?keywords=Secret+Show", "", 1000)
	if err == nil || !strings.HasPrefix(err.Error(), "test: ") || strings.Contains(err.Error(), "Secret") {
		t.Errorf("err = %v; want it prefixed with the provider and without the URL", err)
	}
}

// The default client must refuse to talk to the local network, so a
// provider URL or redirect cannot be used to reach internal services.
func TestNewHTTPClient_RefusesLocalAddresses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("internal service"))
	}))
	defer srv.Close()
	c := NewClient("test", srv.URL, nil, time.Millisecond, 10)
	if _, _, err := c.Get(context.Background(), "/", "", 1000); err == nil {
		t.Fatal("the default client reached 127.0.0.1; it must refuse loopback addresses")
	}
}
