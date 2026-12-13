package auth_test

import (
	"fmt"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"sre-platform/backend/internal/auth"
)

func TestLimiter_SlidingWindow(t *testing.T) {
	clock := newClock()
	l := auth.NewLimiter(3, time.Minute, clock.Now)
	for i := range 3 {
		if !l.Allow("k") {
			t.Fatalf("attempt %d refused under the limit", i)
		}
		clock.Advance(10 * time.Second)
	}
	if l.Allow("k") {
		t.Fatal("fourth attempt in the window allowed")
	}
	if l.Allow("k") {
		t.Fatal("refused attempts must not reset the window")
	}
	if !l.Allow("other") {
		t.Fatal("keys must be independent")
	}
	// First attempt was at t=0; at t=30s it is still inside the window.
	if ra := l.RetryAfter("k"); ra <= 0 || ra > time.Minute {
		t.Fatalf("RetryAfter = %v", ra)
	}
	clock.Advance(31 * time.Second) // t=61s: the t=0 attempt has slid out
	if !l.Allow("k") {
		t.Fatal("attempt refused after the oldest one left the window")
	}
	if l.Allow("k") {
		t.Fatal("window should be full again")
	}
}

func TestLimiter_EvictsStaleKeys(t *testing.T) {
	clock := newClock()
	l := auth.NewLimiter(1, time.Minute, clock.Now)
	for i := range 5000 {
		l.Allow(fmt.Sprintf("spray-%d", i))
	}
	clock.Advance(2 * time.Minute)
	for i := range 10 {
		l.Allow(fmt.Sprintf("fresh-%d", i))
	}
	if n := l.Len(); n > 10 {
		t.Fatalf("stale keys kept after their window passed: %d tracked", n)
	}
}

func TestClientIP(t *testing.T) {
	cases := []struct {
		name, remote, xff, want string
	}{
		{"public peer ignores XFF", "203.0.113.9:5555", "198.51.100.1", "203.0.113.9"},
		{"loopback peer uses rightmost XFF", "127.0.0.1:5555", "6.6.6.6, 198.51.100.7", "198.51.100.7"},
		{"private peer uses rightmost XFF", "10.1.2.3:5555", "spoofed, 198.51.100.7", "198.51.100.7"},
		{"ipv6 loopback", "[::1]:5555", "198.51.100.7", "198.51.100.7"},
		{"private peer without XFF", "10.1.2.3:5555", "", "10.1.2.3"},
		// IPv6 clients are keyed by their /64: a host owns the whole prefix and
		// could otherwise rotate through addresses to dodge the limiter.
		{"ipv6 public peer keyed by /64", "[2001:db8:aaaa:bbbb:1:2:3:4]:5555", "", "2001:db8:aaaa:bbbb::/64"},
		{"ipv6 neighbours share a key", "[2001:db8:aaaa:bbbb:ffff:eeee:dddd:cccc]:5555", "", "2001:db8:aaaa:bbbb::/64"},
		{"ipv6 behind a proxy", "127.0.0.1:5555", "6.6.6.6, 2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
		{"ipv4-mapped ipv6 stays an ipv4 key", "[::ffff:203.0.113.9]:5555", "", "203.0.113.9"},
		{"garbage rightmost falls back to peer", "10.1.2.3:5555", "198.51.100.7, not-an-ip", "10.1.2.3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/", nil)
			r.RemoteAddr = tc.remote
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := auth.ClientIP(r); got != tc.want {
				t.Fatalf("ClientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClientIP_MultipleXFFHeadersUseLastValue(t *testing.T) {
	r := httptest.NewRequest("POST", "/", nil)
	r.RemoteAddr = "127.0.0.1:1"
	r.Header.Add("X-Forwarded-For", "6.6.6.6")
	r.Header.Add("X-Forwarded-For", "198.51.100.7")
	if got := auth.ClientIP(r); got != "198.51.100.7" {
		t.Fatalf("ClientIP = %q", got)
	}
}

// A limit below 1 would refuse everything and make RetryAfter index before
// the first attempt; it is treated as 1 so neither panics nor locks out.
func TestLimiter_NonPositiveLimitActsAsOne(t *testing.T) {
	clock := newClock()
	l := auth.NewLimiter(0, time.Minute, clock.Now)
	if !l.Allow("k") {
		t.Fatal("first attempt refused")
	}
	if l.Allow("k") {
		t.Fatal("second attempt allowed")
	}
	if ra := l.RetryAfter("k"); ra <= 0 || ra > time.Minute {
		t.Fatalf("RetryAfter = %v", ra)
	}
	if ra := l.RetryAfter("never-seen"); ra != 0 {
		t.Fatalf("RetryAfter for an unseen key = %v", ra)
	}
}

func TestClientIP_DifferentIPv6PrefixesDoNotCollide(t *testing.T) {
	key := func(remote string) string {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = remote
		return auth.ClientIP(r)
	}
	if key("[2001:db8:0:1::1]:1") == key("[2001:db8:0:2::1]:1") {
		t.Fatal("two different /64 prefixes share a key")
	}
}

// Without a cap on distinct keys, a flood of fresh keys inside one window
// grows the map without bound. Past the cap, keys the limiter has not seen are
// refused (fail closed) while tracked keys keep working, and room comes back
// as soon as stale keys age out.
func TestLimiter_HardCapOnDistinctKeysFailsClosedForNewKeys(t *testing.T) {
	clock := newClock()
	l := auth.NewLimiter(5, time.Minute, clock.Now)
	for i := range auth.MaxLimiterKeys {
		if !l.Allow(fmt.Sprintf("k-%d", i)) {
			t.Fatalf("key %d refused below the cap", i)
		}
	}
	if l.Allow("one-too-many") {
		t.Fatal("a new key was admitted past the cap")
	}
	if n := l.Len(); n > auth.MaxLimiterKeys {
		t.Fatalf("limiter tracks %d keys, cap is %d", n, auth.MaxLimiterKeys)
	}
	if !l.Allow("k-0") {
		t.Fatal("an already tracked key was refused once the cap was reached")
	}
	clock.Advance(2 * time.Minute) // every tracked key is stale now
	if !l.Allow("one-too-many") {
		t.Fatal("new key still refused after the stale keys aged out")
	}
	if n := l.Len(); n > 2 {
		t.Fatalf("stale keys kept after their window passed: %d tracked", n)
	}
}

// At the cap every refused new key must not trigger a full sweep, or the cap
// itself becomes a CPU amplifier for an attacker spraying keys.
func TestLimiter_RefusalsAtTheCapDoNotSweepEveryTime(t *testing.T) {
	clock := newClock()
	l := auth.NewLimiter(5, time.Hour, clock.Now)
	for i := range auth.MaxLimiterKeys {
		l.Allow(fmt.Sprintf("k-%d", i))
	}
	start := time.Now()
	for i := range 2000 {
		if l.Allow(fmt.Sprintf("spray-%d", i)) {
			t.Fatal("new key admitted at the cap")
		}
	}
	// 2000 full sweeps of 50k keys would take many seconds; amortised it is milliseconds.
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("2000 refusals at the cap took %v: each one swept the map", d)
	}
}

func mustCIDRs(t *testing.T, cidrs ...string) []*net.IPNet {
	t.Helper()
	var out []*net.IPNet
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

// A 100.64.0.0/10 (carrier-grade NAT) peer is neither loopback nor private, so
// by default its X-Forwarded-For is ignored; it is trusted only when the
// operator lists its range in TRUSTED_PROXY_CIDRS.
func TestClientIPTrusting_CIDRs(t *testing.T) {
	cgnat := mustCIDRs(t, "100.64.0.0/10")
	cases := []struct {
		name, remote, xff string
		trusted           []*net.IPNet
		want              string
	}{
		{"cgnat peer not trusted by default", "100.64.1.2:1", "198.51.100.7", nil, "100.64.1.2"},
		{"cgnat peer trusted when configured", "100.64.1.2:1", "6.6.6.6, 198.51.100.7", cgnat, "198.51.100.7"},
		{"peer outside the configured range is not trusted", "203.0.113.9:1", "198.51.100.7", cgnat, "203.0.113.9"},
		{"configured list replaces the private default", "10.1.2.3:1", "198.51.100.7", cgnat, "10.1.2.3"},
		{"configured peer without XFF", "100.64.1.2:1", "", cgnat, "100.64.1.2"},
		{"ipv6 range", "[fd00::5]:1", "198.51.100.7", mustCIDRs(t, "fd00::/8"), "198.51.100.7"},
		{"ipv4-mapped peer matches an ipv4 range", "[::ffff:100.64.1.2]:1", "198.51.100.7", cgnat, "198.51.100.7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/", nil)
			r.RemoteAddr = tc.remote
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := auth.ClientIPTrusting(r, tc.trusted); got != tc.want {
				t.Fatalf("ClientIPTrusting = %q, want %q", got, tc.want)
			}
		})
	}
}
