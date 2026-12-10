// Package wsticket issues the short-lived, single-use tickets that
// authenticate a browser WebSocket. A browser cannot set an Authorization
// header on a WebSocket handshake, and a long-lived token in the URL leaks
// into logs and history; so a signed-in user asks the HTTP API for a ticket
// (POST /api/topology/ticket) and presents it once, within a minute, as
// ?ticket=. A ticket that leaks is worthless after its first use or its
// expiry.
package wsticket

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"
)

const (
	// DefaultTTL is how long a ticket stays valid.
	DefaultTTL = 60 * time.Second
	// MaxTickets bounds the tickets held at once. A signed-in user could
	// otherwise mint without limit inside one TTL; past the cap the oldest
	// tickets are dropped, so the newest always works.
	MaxTickets = 10_000
)

type entry struct {
	userID  string
	expires time.Time
}

// queued remembers mint order. Every ticket has the same TTL, so mint order
// is expiry order and the head is always the next one to expire.
type queued struct {
	key     [sha256.Size]byte
	expires time.Time
}

// Store holds the outstanding tickets. It is safe for concurrent use.
type Store struct {
	ttl time.Duration
	now func() time.Time

	mu      sync.Mutex
	tickets map[[sha256.Size]byte]entry // keyed by sha256(ticket), never the ticket
	order   []queued
}

// New returns a Store. A ttl <= 0 means DefaultTTL; a nil now means time.Now.
func New(ttl time.Duration, now func() time.Time) *Store {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if now == nil {
		now = time.Now
	}
	return &Store{ttl: ttl, now: now, tickets: map[[sha256.Size]byte]entry{}}
}

// Mint issues a ticket for userID: 32 random bytes, base64url without padding.
// Expired tickets are purged first, so the map only ever holds live ones.
func (s *Store) Mint(userID string) (ticket string, expires time.Time) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// crypto/rand failing means the OS entropy source is broken; a
		// predictable ticket would be worse than stopping.
		panic("wsticket: random source failed: " + err.Error())
	}
	ticket = base64.RawURLEncoding.EncodeToString(raw[:])
	key := sha256.Sum256([]byte(ticket))

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	expires = now.Add(s.ttl)
	s.purgeLocked(now)
	for len(s.order) >= MaxTickets {
		s.dropHeadLocked()
	}
	s.tickets[key] = entry{userID: userID, expires: expires}
	s.order = append(s.order, queued{key: key, expires: expires})
	return ticket, expires
}

// Redeem consumes ticket and returns the user it was minted for. A ticket
// works once: redeeming deletes it whether or not it had expired.
func (s *Store) Redeem(ticket string) (userID string, ok bool) {
	if ticket == "" || len(ticket) > 128 {
		return "", false
	}
	key := sha256.Sum256([]byte(ticket))
	s.mu.Lock()
	defer s.mu.Unlock()
	e, found := s.tickets[key]
	if !found {
		return "", false
	}
	delete(s.tickets, key)
	if !s.now().Before(e.expires) {
		return "", false
	}
	return e.userID, true
}

// Len is the number of live (minted, unredeemed, unpurged) tickets.
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.tickets)
}

func (s *Store) purgeLocked(now time.Time) {
	for len(s.order) > 0 && !now.Before(s.order[0].expires) {
		s.dropHeadLocked()
	}
}

func (s *Store) dropHeadLocked() {
	delete(s.tickets, s.order[0].key)
	s.order = s.order[1:]
}
