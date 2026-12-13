package wsticket_test

import (
	"encoding/base64"
	"fmt"
	"sync"
	"testing"
	"time"

	"sre-platform/backend/internal/wsticket"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)} }
func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestMint_ReturnsA32ByteBase64URLTicketAndItsExpiry(t *testing.T) {
	c := newClock()
	s := wsticket.New(0, c.Now) // 0 = the 60 s default
	ticket, exp := s.Mint("user-1")
	raw, err := base64.RawURLEncoding.DecodeString(ticket)
	if err != nil || len(raw) != 32 {
		t.Fatalf("ticket %q: %d bytes, err %v; want 32 bytes of unpadded base64url", ticket, len(raw), err)
	}
	if want := c.Now().Add(60 * time.Second); !exp.Equal(want) {
		t.Fatalf("expires %v, want %v", exp, want)
	}
}

func TestMint_TicketsAreUnique(t *testing.T) {
	s := wsticket.New(time.Minute, nil)
	seen := map[string]bool{}
	for range 1000 {
		tk, _ := s.Mint("u")
		if seen[tk] {
			t.Fatal("duplicate ticket")
		}
		seen[tk] = true
	}
}

func TestRedeem_ReturnsTheUserOnceThenForgets(t *testing.T) {
	s := wsticket.New(time.Minute, newClock().Now)
	tk, _ := s.Mint("user-7")
	if id, ok := s.Redeem(tk); !ok || id != "user-7" {
		t.Fatalf("first redeem = %q, %v", id, ok)
	}
	if id, ok := s.Redeem(tk); ok || id != "" {
		t.Fatalf("second redeem = %q, %v; a ticket is single use", id, ok)
	}
}

func TestRedeem_RejectsUnknownEmptyAndMalformedTickets(t *testing.T) {
	s := wsticket.New(time.Minute, nil)
	s.Mint("u")
	for _, tk := range []string{"", "nope", "AAAA", string(make([]byte, 5000))} {
		if _, ok := s.Redeem(tk); ok {
			t.Errorf("redeemed %q", tk)
		}
	}
}

func TestRedeem_ExpiredTicketIsRefusedAndRemoved(t *testing.T) {
	c := newClock()
	s := wsticket.New(60*time.Second, c.Now)
	tk, _ := s.Mint("u")
	c.Advance(59 * time.Second)
	// Not redeemed yet: still valid one second before the deadline.
	tk2, _ := s.Mint("u2")
	if _, ok := s.Redeem(tk); !ok {
		t.Fatal("ticket refused before it expired")
	}
	c.Advance(61 * time.Second)
	if _, ok := s.Redeem(tk2); ok {
		t.Fatal("expired ticket redeemed")
	}
	if n := s.Len(); n != 0 {
		t.Fatalf("expired ticket kept: %d tickets held", n)
	}
}

func TestRedeem_ExactlyAtExpiryIsRefused(t *testing.T) {
	c := newClock()
	s := wsticket.New(time.Minute, c.Now)
	tk, exp := s.Mint("u")
	c.Advance(exp.Sub(c.Now()))
	if _, ok := s.Redeem(tk); ok {
		t.Fatal("ticket redeemed at its expiry instant")
	}
}

func TestMint_PurgesExpiredTickets(t *testing.T) {
	c := newClock()
	s := wsticket.New(time.Minute, c.Now)
	for range 50 {
		s.Mint("u")
	}
	c.Advance(2 * time.Minute)
	s.Mint("fresh")
	if n := s.Len(); n != 1 {
		t.Fatalf("%d tickets held after the old ones expired, want 1", n)
	}
}

// A signed-in user must not be able to grow the map without bound inside one
// TTL: past the cap the soonest-to-expire tickets are dropped.
func TestMint_IsBounded(t *testing.T) {
	s := wsticket.New(time.Hour, newClock().Now)
	var first string
	for i := range wsticket.MaxTickets + 500 {
		tk, _ := s.Mint(fmt.Sprintf("u%d", i))
		if i == 0 {
			first = tk
		}
	}
	if n := s.Len(); n > wsticket.MaxTickets {
		t.Fatalf("%d tickets held, cap is %d", n, wsticket.MaxTickets)
	}
	if _, ok := s.Redeem(first); ok {
		t.Fatal("the oldest ticket survived eviction at the cap")
	}
	tk, _ := s.Mint("latest")
	if id, ok := s.Redeem(tk); !ok || id != "latest" {
		t.Fatal("the newest ticket must always be redeemable")
	}
}

// The map must not hold the ticket itself: a memory dump or debug print of the
// store should not yield credentials that are still valid.
func TestStore_DoesNotRetainTicketPlaintext(t *testing.T) {
	s := wsticket.New(time.Minute, nil)
	tk, _ := s.Mint("u")
	if got := fmt.Sprintf("%v %+v %#v", s, s, s); contains(got, tk) {
		t.Fatalf("formatting the store printed a live ticket: %s", got)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// Under -race: many minters and redeemers; every ticket redeems exactly once.
func TestConcurrentMintAndRedeem_EachTicketRedeemsExactlyOnce(t *testing.T) {
	s := wsticket.New(time.Minute, nil)
	const workers, perWorker, redeemers = 16, 100, 4
	tickets := make(chan string, workers*perWorker)

	var minters sync.WaitGroup
	for w := range workers {
		minters.Add(1)
		go func() {
			defer minters.Done()
			for range perWorker {
				tk, _ := s.Mint(fmt.Sprintf("user-%d", w))
				tickets <- tk
			}
		}()
	}
	go func() { minters.Wait(); close(tickets) }()

	var (
		mu        sync.Mutex
		successes int
		wg        sync.WaitGroup
	)
	for range redeemers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tk := range tickets {
				// Every redeemer races the others for the same ticket twice.
				var got [2]bool
				var inner sync.WaitGroup
				for i := range got {
					inner.Add(1)
					go func() {
						defer inner.Done()
						_, got[i] = s.Redeem(tk)
					}()
				}
				inner.Wait()
				n := 0
				for _, ok := range got {
					if ok {
						n++
					}
				}
				mu.Lock()
				successes += n
				mu.Unlock()
				if n != 1 {
					t.Errorf("ticket redeemed %d times in a race, want exactly 1", n)
				}
			}
		}()
	}
	wg.Wait()
	if successes != workers*perWorker {
		t.Fatalf("%d redemptions, want %d", successes, workers*perWorker)
	}
	if s.Len() != 0 {
		t.Fatalf("%d tickets left", s.Len())
	}
}
