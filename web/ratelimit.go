package web

import (
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

var errTooManyRequests = NewError(http.StatusTooManyRequests, "too many requests, try again later")

// RateLimit lets each client make n requests per period, earned back evenly over the period, and answers the rest with 429 and Retry-After.
// key tells clients apart, such as ClientIP; behind a reverse proxy, name it with TrustedProxies, or every client shares the proxy's count.
// Every route the middleware is used on shares the same counts; call RateLimit again for separate ones.
// It panics when n or period is not positive or key is nil.
// Counts live in this process, so each instance of the app allows n on its own.
func RateLimit(n int, period time.Duration, key func(*http.Request) string) Middleware {
	// ponytail: per-process counts; move them to a shared store when running several instances.
	if n <= 0 || period <= 0 || key == nil {
		panic(fmt.Sprintf("web: RateLimit needs a positive limit and period and a key function, got %d per %s", n, period))
	}
	l := &limiter{interval: period / time.Duration(n), period: period, full: make(map[string]time.Time), lastSweep: time.Now()}
	return func(next Handler) Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			if wait := l.wait(key(r), time.Now()); wait > 0 {
				w.Header().Set("Retry-After", strconv.FormatFloat(math.Ceil(wait.Seconds()), 'f', 0, 64))
				return errTooManyRequests
			}
			return next(w, r)
		}
	}
}

// limiter is the generic cell rate algorithm: full holds when each client's allowance is complete again.
type limiter struct {
	mu        sync.Mutex
	interval  time.Duration
	period    time.Duration
	full      map[string]time.Time
	lastSweep time.Time
}

// wait counts a request from key at now and returns 0, or how long the client must wait when it is over the limit.
// ponytail: the sweep scans every client once per period under the lock; memory grows with distinct clients per period.
func (l *limiter) wait(key string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) >= l.period {
		for k, t := range l.full {
			if !t.After(now) {
				delete(l.full, k)
			}
		}
		l.lastSweep = now
	}
	full := l.full[key]
	if full.Before(now) {
		full = now
	}
	if over := full.Add(l.interval).Sub(now) - l.period; over > 0 {
		return over
	}
	l.full[key] = full.Add(l.interval)
	return 0
}

// ClientIP returns the address the request came from, with IPv6 addresses cut to their /64 network, which a single client often controls.
// Behind a reverse proxy this is the proxy's address, unless the router trusts it with TrustedProxies.
func ClientIP(r *http.Request) string {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	addr := ap.Addr().Unmap()
	if addr.Is4() {
		return addr.String()
	}
	p, _ := addr.WithZone("").Prefix(64)
	return p.String()
}
