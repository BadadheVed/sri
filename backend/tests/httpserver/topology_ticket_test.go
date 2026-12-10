package httpserver_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"sre-platform/backend/internal/httpserver"
	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
	"sre-platform/backend/internal/topology"
	"sre-platform/backend/internal/wsticket"
)

const ticketAllowedOrigin = "https://app.sage.example"

// ticketServer serves the topology handler with ticket auth and an origin
// allowlist; token is the legacy ?token= value ("" disables it).
func ticketServer(t *testing.T, token string) (*httptest.Server, *wsticket.Store) {
	t.Helper()
	tickets := wsticket.New(time.Minute, nil)
	hub := topology.NewHub(newTopoProvider())
	h := httpserver.NewTopologyWSHandlerWithOptions(hub, token, httpserver.TopologyWSOptions{
		Tickets:        tickets,
		AllowedOrigins: []string{ticketAllowedOrigin + "/"},
	})
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	return server, tickets
}

func dialWith(server *httptest.Server, query, origin string) (*websocket.Conn, *http.Response, error) {
	hdr := http.Header{}
	if origin != "" {
		hdr.Set("Origin", origin)
	}
	return websocket.DefaultDialer.Dial(wsURL(server)+query, hdr)
}

func wantRejected(t *testing.T, what string, resp *http.Response, err error, status int) {
	t.Helper()
	if err == nil || resp == nil || resp.StatusCode != status {
		t.Fatalf("%s: want %d before upgrade, got %+v (%v)", what, status, resp, err)
	}
}

func TestTopologyWS_TicketIsAcceptedOnceThenRejected(t *testing.T) {
	server, tickets := ticketServer(t, "")
	tk, _ := tickets.Mint("user-1")

	conn, resp, err := dialWith(server, "?ticket="+tk, "")
	if err != nil {
		t.Fatalf("first use: %v (%+v)", err, resp)
	}
	defer conn.Close()
	if f := mustFrame(t, conn); f.Type != "namespaces" {
		t.Fatalf("first frame = %+v", f)
	}

	_, resp, err = dialWith(server, "?ticket="+tk, "")
	wantRejected(t, "reused ticket", resp, err, http.StatusUnauthorized)
}

func TestTopologyWS_NeitherCredentialIs401BeforeUpgrade(t *testing.T) {
	server, _ := ticketServer(t, "legacy")
	for _, q := range []string{"", "?ticket=", "?ticket=nope", "?token=wrong", "?token=", "?ticket=&token="} {
		_, resp, err := dialWith(server, q, "")
		wantRejected(t, "query "+q, resp, err, http.StatusUnauthorized)
	}
}

func TestTopologyWS_ExpiredTicketIsRejected(t *testing.T) {
	now := time.Now()
	tickets := wsticket.New(time.Minute, func() time.Time { return now })
	hub := topology.NewHub(newTopoProvider())
	server := httptest.NewServer(httpserver.NewTopologyWSHandlerWithOptions(hub, "", httpserver.TopologyWSOptions{Tickets: tickets}))
	t.Cleanup(server.Close)
	tk, _ := tickets.Mint("u")
	now = now.Add(2 * time.Minute)
	_, resp, err := dialWith(server, "?ticket="+tk, "")
	wantRejected(t, "expired ticket", resp, err, http.StatusUnauthorized)
}

func TestTopologyWS_LegacyTokenStillWorksAlongsideTickets(t *testing.T) {
	server, _ := ticketServer(t, "legacy")
	conn, resp, err := dialWith(server, "?token=legacy", "")
	if err != nil {
		t.Fatalf("legacy token: %v (%+v)", err, resp)
	}
	conn.Close()
}

func TestTopologyWS_TicketsDoNotEnableTheLegacyEmptyToken(t *testing.T) {
	// No legacy token configured: an empty presented token must not pass just
	// because a ticket store exists.
	server, _ := ticketServer(t, "")
	_, resp, err := dialWith(server, "?token=", "")
	wantRejected(t, "empty token", resp, err, http.StatusUnauthorized)
}

func TestTopologyWS_OriginAllowlist(t *testing.T) {
	server, tickets := ticketServer(t, "legacy")
	host := strings.TrimPrefix(server.URL, "http://")

	accepted := map[string]string{
		"no Origin header (non-browser client)": "",
		"same host as the request":              "http://" + host,
		"allowlisted origin":                    ticketAllowedOrigin,
		"allowlisted origin, different case":    "HTTPS://APP.SAGE.EXAMPLE",
	}
	for name, origin := range accepted {
		tk, _ := tickets.Mint("u")
		conn, resp, err := dialWith(server, "?ticket="+tk, origin)
		if err != nil {
			t.Errorf("%s: %v (%+v)", name, err, resp)
			continue
		}
		conn.Close()
	}

	rejected := map[string]string{
		"foreign origin":       "https://evil.example",
		"lookalike of allowed": "https://app.sage.example.evil.example",
		"literal null origin":  "null",
		"same host other port": "http://" + strings.Split(host, ":")[0] + ":1",
		"unparsable origin":    "http://[::1",
	}
	for name, origin := range rejected {
		tk, _ := tickets.Mint("u")
		_, resp, err := dialWith(server, "?ticket="+tk, origin)
		wantRejected(t, name+" (ticket)", resp, err, http.StatusForbidden)
		_, resp, err = dialWith(server, "?token=legacy", origin)
		wantRejected(t, name+" (legacy token)", resp, err, http.StatusForbidden)
	}
}

// A page on a foreign origin that obtained a ticket must not be able to burn
// it, and must learn nothing: the origin is checked before the ticket is spent.
func TestTopologyWS_RejectedOriginDoesNotConsumeTheTicket(t *testing.T) {
	server, tickets := ticketServer(t, "")
	tk, _ := tickets.Mint("u")
	_, resp, err := dialWith(server, "?ticket="+tk, "https://evil.example")
	wantRejected(t, "foreign origin", resp, err, http.StatusForbidden)
	conn, resp, err := dialWith(server, "?ticket="+tk, ticketAllowedOrigin)
	if err != nil {
		t.Fatalf("ticket was spent by the rejected request: %v (%+v)", err, resp)
	}
	conn.Close()
}

// The old handler accepted every Origin. Without any allowlist configured the
// default is still same-host only.
func TestTopologyWS_DefaultOriginPolicyIsSameHostOnly(t *testing.T) {
	hub := topology.NewHub(newTopoProvider())
	server := httptest.NewServer(httpserver.NewTopologyWSHandler(hub, "tok"))
	t.Cleanup(server.Close)
	_, resp, err := dialWith(server, "?token=tok", "https://evil.example")
	wantRejected(t, "foreign origin", resp, err, http.StatusForbidden)
	conn, resp, err := dialWith(server, "?token=tok", "http://"+strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatalf("same-host origin: %v (%+v)", err, resp)
	}
	conn.Close()
}

func TestRouter_TopologyRegisteredForTicketsEvenWithoutLegacyToken(t *testing.T) {
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	hub := topology.NewHub(newTopoProvider())
	tickets := wsticket.New(time.Minute, nil)
	build := func(opts ...httpserver.RouterOption) *httptest.Server {
		router := httpserver.NewRouter(slackClient, store.NewMemoryStore(), &fakeDiagnosisReceiver{}, testDiagnosisToken, httpserver.NewMetricsHub(), testMCPReadonlyToken, hub, "", opts...)
		s := httptest.NewServer(router)
		t.Cleanup(s.Close)
		return s
	}

	with := build(httpserver.WithTopologyTickets(tickets, []string{ticketAllowedOrigin}))
	tk, _ := tickets.Mint("u")
	conn, resp, err := dialWith(with, "/ws/topology?ticket="+tk, ticketAllowedOrigin)
	if err != nil {
		t.Fatalf("ticket via the router: %v (%+v)", err, resp)
	}
	conn.Close()
	_, resp, err = dialWith(with, "/ws/topology?token=", "")
	wantRejected(t, "empty token via the router", resp, err, http.StatusUnauthorized)

	without := build()
	_, resp, err = dialWith(without, "/ws/topology?token=", "")
	wantRejected(t, "no token and no tickets", resp, err, http.StatusNotFound)
}
