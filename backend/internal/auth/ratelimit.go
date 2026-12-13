package auth

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Limiter is an in-memory sliding-window rate limiter. In memory is enough
// because the backend runs as a single replica; a restart resets it.
type Limiter struct {
	max    int
	window time.Duration
	now    func() time.Time

	mu   sync.Mutex
	hits map[string][]time.Time // per key, oldest first, all inside the window
	// Stale keys are swept when the map reaches sweepAt keys (a flood of
	// distinct keys inside one window) or when a full window has passed since
	// lastSweep (keys that were never seen again). sweepAt tracks twice the
	// live set, so sweeping stays amortised O(1) per call and memory stays
	// bounded by the keys active in roughly one window.
	sweepAt   int
	lastSweep time.Time
}

const minSweepAt = 1024

// MaxLimiterKeys is a hard cap on distinct keys a Limiter tracks. Sweeping
// bounds memory to the keys active in one window, but an attacker who sprays
// fresh keys inside a window (an IPv6 /64 per request, random email
// addresses) can still make that large. Once the cap is reached, keys the
// limiter has not seen are refused (fail closed) until stale ones age out;
// keys already tracked keep their normal budget.
const MaxLimiterKeys = 50_000

// capSweepEvery spaces the sweeps attempted while the limiter sits at its
// cap, so a stream of refused new keys cannot make every call an O(n) scan.
const capSweepEvery = time.Second

func NewLimiter(max int, window time.Duration, now func() time.Time) *Limiter {
	if now == nil {
		now = time.Now
	}
	// A limit below 1 would refuse everything; treat it as 1 so RetryAfter
	// always has an attempt to count back from.
	if max < 1 {
		max = 1
	}
	return &Limiter{max: max, window: window, now: now, hits: map[string][]time.Time{}, sweepAt: minSweepAt, lastSweep: now()}
}

// Allow records an attempt for key and reports whether it is within the
// limit. Refused attempts are not recorded, so hammering does not extend
// the lockout indefinitely.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.hits) >= l.sweepAt || now.Sub(l.lastSweep) >= l.window {
		l.sweepLocked(now)
	}
	h := l.pruneLocked(key, now)
	if len(h) >= l.max {
		return false
	}
	if len(h) == 0 && len(l.hits) >= MaxLimiterKeys {
		// A new key at the cap: evict what is stale first, but not more often
		// than capSweepEvery, then refuse if there is still no room.
		if now.Sub(l.lastSweep) >= min(l.window, capSweepEvery) {
			l.sweepLocked(now)
		}
		if len(l.hits) >= MaxLimiterKeys {
			return false
		}
	}
	l.hits[key] = append(h, now)
	return true
}

// RetryAfter is how long until key may make another attempt (0 if it may now).
func (l *Limiter) RetryAfter(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	h := l.pruneLocked(key, now)
	if len(h) < l.max {
		return 0
	}
	return h[len(h)-l.max].Add(l.window).Sub(now)
}

// Len is the number of keys currently tracked.
func (l *Limiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.hits)
}

// pruneLocked drops key's attempts that have left the window and returns the rest.
func (l *Limiter) pruneLocked(key string, now time.Time) []time.Time {
	h := l.hits[key]
	cutoff := now.Add(-l.window)
	i := 0
	for i < len(h) && !h[i].After(cutoff) {
		i++
	}
	if i == len(h) {
		delete(l.hits, key)
		return nil
	}
	h = h[i:]
	l.hits[key] = h
	return h
}

func (l *Limiter) sweepLocked(now time.Time) {
	for key := range l.hits {
		l.pruneLocked(key, now)
	}
	l.sweepAt = max(2*len(l.hits), minSweepAt)
	l.lastSweep = now
}

// ClientIP is the rate-limit key for the caller's address.
//
// When the TCP peer is loopback or a private address it is our own Next.js
// proxy (usually behind an ingress), which passes X-Forwarded-For through
// unchanged; the ingress APPENDS the real client on the right. We therefore
// use the RIGHTMOST entry: everything to its left came from the client and
// can be forged to dodge the limiter. A public peer talks to us directly, so
// the header is ignored and RemoteAddr is the truth.
//
// TRUSTED_PROXY_CIDRS can replace the loopback/private test with an explicit
// list of ranges (see ClientIPTrusting), for ingress addresses outside them,
// such as 100.64.0.0/10 on some clouds.
//
// IPv6 clients are keyed by their /64 ("2001:db8:1:2::/64"): one subscriber
// is routinely handed a whole /64 and could otherwise rotate through its
// addresses to get a fresh budget each time.
func ClientIP(r *http.Request) string { return ClientIPTrusting(r, nil) }

// ClientIPTrusting is ClientIP with an explicit set of proxy ranges. A nil or
// empty trusted list means the default (loopback and private peers); otherwise
// ONLY a peer inside one of the ranges has its X-Forwarded-For honoured.
func ClientIPTrusting(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil {
		return host
	}
	if !isTrustedProxy(peer, trusted) {
		return ipKey(peer)
	}
	values := r.Header.Values("X-Forwarded-For")
	if len(values) == 0 {
		return ipKey(peer)
	}
	parts := strings.Split(values[len(values)-1], ",")
	if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
		return ipKey(ip)
	}
	return ipKey(peer)
}

func isTrustedProxy(peer net.IP, trusted []*net.IPNet) bool {
	if len(trusted) == 0 {
		return peer.IsLoopback() || peer.IsPrivate()
	}
	for _, n := range trusted {
		if n.Contains(peer) {
			return true
		}
	}
	return false
}

// ipKey is the limiter key for an address: IPv4 as is, IPv6 as its /64.
func ipKey(ip net.IP) string {
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}
