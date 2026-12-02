package middleware

import (
	"context"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Login throttling. Each attempt costs one PBKDF2 hash (hundreds of ms of
// CPU on a NAS), so without limits the login endpoint is both a password
// guessing oracle and a way to pin every core.
const (
	// loginBurst attempts are allowed at once per client address...
	loginBurst = 10
	// ...then one more every loginRefill.
	loginRefill = 6 * time.Second
	// maxConcurrentHashes caps password checks running at the same time,
	// across all clients.
	maxConcurrentHashes = 4
	// limiterIdle is how long an address's limiter is kept after its last
	// attempt.
	limiterIdle = 30 * time.Minute
)

type loginLimiter struct {
	now func() time.Time

	mu      sync.Mutex
	clients map[string]*clientLimit

	hashSlots chan struct{}
}

type clientLimit struct {
	lim      *rate.Limiter
	lastSeen time.Time
}

func newLoginLimiter(now func() time.Time) *loginLimiter {
	return &loginLimiter{
		now:       now,
		clients:   make(map[string]*clientLimit),
		hashSlots: make(chan struct{}, maxConcurrentHashes),
	}
}

// allow reports whether addr may attempt a login now. When it may not, it
// also returns how long until the next attempt is allowed.
func (l *loginLimiter) allow(addr string) (bool, time.Duration) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.clients) > 1024 {
		for k, c := range l.clients {
			if now.Sub(c.lastSeen) > limiterIdle {
				delete(l.clients, k)
			}
		}
	}
	c, ok := l.clients[addr]
	if !ok {
		c = &clientLimit{lim: rate.NewLimiter(rate.Every(loginRefill), loginBurst)}
		l.clients[addr] = c
	}
	c.lastSeen = now
	r := c.lim.ReserveN(now, 1)
	if d := r.DelayFrom(now); d > 0 {
		r.CancelAt(now)
		return false, d
	}
	return true, 0
}

// acquireHash waits for a free password-check slot. It returns false if
// ctx ends first (the client went away).
func (l *loginLimiter) acquireHash(ctx context.Context) bool {
	select {
	case l.hashSlots <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (l *loginLimiter) releaseHash() { <-l.hashSlots }
