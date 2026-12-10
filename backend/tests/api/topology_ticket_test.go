package api_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"
)

type ticketJSON struct {
	Ticket    string `json:"ticket"`
	ExpiresAt string `json:"expires_at"`
}

func TestTopologyTicket_MintsASingleUseTicketForTheCaller(t *testing.T) {
	e := newProductEnv(t)
	before := time.Now()
	w := e.asViewer("POST", "/topology/ticket", nil)
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "ticket response", w.Body.Bytes(), "ticket", "expires_at")
	tk := decode[ticketJSON](t, w)
	if raw, err := base64.RawURLEncoding.DecodeString(tk.Ticket); err != nil || len(raw) != 32 {
		t.Fatalf("ticket %q: %v", tk.Ticket, err)
	}
	exp, err := time.Parse(time.RFC3339, tk.ExpiresAt)
	if err != nil || !strings.HasSuffix(tk.ExpiresAt, "Z") {
		t.Fatalf("expires_at %q", tk.ExpiresAt)
	}
	if d := exp.Sub(before); d < 55*time.Second || d > 65*time.Second {
		t.Fatalf("expires in %v, want about 60 s", d)
	}
	id, ok := e.tickets.Redeem(tk.Ticket)
	if !ok || id != e.viewerUser.ID {
		t.Fatalf("redeem = %q, %v; want the viewer's id %q", id, ok, e.viewerUser.ID)
	}
	if _, ok := e.tickets.Redeem(tk.Ticket); ok {
		t.Fatal("ticket redeemed twice")
	}
}

func TestTopologyTicket_EveryCallMintsADifferentTicket(t *testing.T) {
	e := newProductEnv(t)
	a := decode[ticketJSON](t, e.asAdmin("POST", "/topology/ticket", nil)).Ticket
	b := decode[ticketJSON](t, e.asAdmin("POST", "/topology/ticket", nil)).Ticket
	if a == b {
		t.Fatal("two calls returned the same ticket")
	}
}

func TestTopologyTicket_NeedsASessionAndAnOrigin(t *testing.T) {
	e := newProductEnv(t)
	wantError(t, e.do("POST", "/topology/ticket", nil), http.StatusUnauthorized, "unauthenticated")
	wantError(t, e.asViewer("POST", "/topology/ticket", nil, withOrigin("https://evil.example")), http.StatusForbidden, "csrf_rejected")
	wantError(t, e.asViewer("POST", "/topology/ticket", nil, withOrigin("")), http.StatusForbidden, "csrf_rejected")
	// A ticket is never issued by a GET: that could be triggered cross-site.
	if w := e.asViewer("GET", "/topology/ticket", nil); w.Code != http.StatusMethodNotAllowed && w.Code != http.StatusNotFound {
		t.Fatalf("GET = %d", w.Code)
	}
	if e.tickets.Len() != 0 {
		t.Fatalf("%d tickets minted by refused requests", e.tickets.Len())
	}
}

func TestTopologyTicket_DisabledWithoutAStore(t *testing.T) {
	e := newProductEnv(t, withoutTickets())
	wantError(t, e.asViewer("POST", "/topology/ticket", nil), http.StatusServiceUnavailable, "topology_disabled")
}

func TestTopologyTicket_RateLimitedPerUser(t *testing.T) {
	e := newProductEnv(t)
	for i := range 30 {
		if w := e.asViewer("POST", "/topology/ticket", nil); w.Code != http.StatusOK {
			t.Fatalf("ticket %d: %d %s", i+1, w.Code, w.Body)
		}
	}
	w := e.asViewer("POST", "/topology/ticket", nil)
	wantError(t, w, http.StatusTooManyRequests, "rate_limited")
	if w.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	// Another user is unaffected, and the window slides.
	mustStatus(t, e.asAdmin("POST", "/topology/ticket", nil), http.StatusOK)
	e.clock.Advance(61 * time.Second)
	mustStatus(t, e.asViewer("POST", "/topology/ticket", nil), http.StatusOK)
}
