package admin

import (
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	loginBurst   = 5
	loginRefill  = 5 * time.Minute
	loginIdleTTL = loginBurst * loginRefill
)

type loginBucket struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

type loginLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*loginBucket
	lastSweep time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{buckets: map[string]*loginBucket{}}
}

// take spends an attempt before the password is checked, so parallel guesses
// cannot all pass on the same remaining attempt.
func (l *loginLimiter) take(client string, now time.Time) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) >= time.Minute {
		for key, bucket := range l.buckets {
			if now.Sub(bucket.lastSeen) >= loginIdleTTL {
				delete(l.buckets, key)
			}
		}
		l.lastSweep = now
	}
	bucket, ok := l.buckets[client]
	if !ok {
		bucket = &loginBucket{limiter: rate.NewLimiter(rate.Every(loginRefill), loginBurst)}
		l.buckets[client] = bucket
	}
	bucket.lastSeen = now
	if bucket.limiter.AllowN(now, 1) {
		return 0, true
	}
	return time.Duration((1 - bucket.limiter.TokensAt(now)) * float64(loginRefill)), false
}

func (l *loginLimiter) clear(client string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, client)
}

// loginClient trusts CF-Connecting-IP only from cloudflared on loopback.
func loginClient(r *http.Request) string {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(peer)
	if err != nil {
		return peer
	}
	if addr.IsLoopback() {
		if forwarded, err := netip.ParseAddr(r.Header.Get("CF-Connecting-IP")); err == nil {
			addr = forwarded
		}
	}
	return addr.Unmap().WithZone("").String()
}

// loginBucketKey groups IPv6 by /64, which a single visitor usually controls.
func loginBucketKey(client string) string {
	addr, err := netip.ParseAddr(client)
	if err != nil || addr.Is4() {
		return client
	}
	prefix, err := addr.Prefix(64)
	if err != nil {
		return client
	}
	return prefix.String()
}

func limitLogin(login func(http.ResponseWriter, *http.Request) bool, now func() time.Time) http.HandlerFunc {
	limiter := newLoginLimiter()
	return func(w http.ResponseWriter, r *http.Request) {
		client := loginClient(r)
		key := loginBucketKey(client)
		wait, ok := limiter.take(key, now())
		if !ok {
			slog.Warn("loyal-admin login", "outcome", "rate_limited", "client", client)
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
			http.Error(w, "Too many login attempts. Try again in a few minutes.", http.StatusTooManyRequests)
			return
		}
		if !login(w, r) {
			slog.Warn("loyal-admin login", "outcome", "rejected", "client", client)
			return
		}
		limiter.clear(key)
		slog.Info("loyal-admin login", "outcome", "accepted", "client", client)
	}
}
