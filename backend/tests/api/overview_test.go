package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

type overviewJSON struct {
	CountsByState map[string]int `json:"counts_by_state"`
	Open          int            `json:"open"`
	MTTR          *float64       `json:"mttr_seconds_median"`
	Window        string         `json:"window"`
}

func TestOverview_ShapeAndZeroFilledStates(t *testing.T) {
	e := newProductEnv(t)
	w := e.asViewer("GET", "/overview", nil)
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "overview", w.Body.Bytes(), "counts_by_state", "open", "mttr_seconds_median", "window")
	o := decode[overviewJSON](t, w)
	if o.Window != "7d" {
		t.Errorf("default window = %q, want 7d", o.Window)
	}
	if o.Open != 0 || o.MTTR != nil {
		t.Errorf("empty overview = %+v", o)
	}
	if len(o.CountsByState) != len(allStates) {
		t.Errorf("counts_by_state = %v", o.CountsByState)
	}
	for _, s := range allStates {
		if v, ok := o.CountsByState[s]; !ok || v != 0 {
			t.Errorf("state %s = %d (present %v), want a 0 default", s, v, ok)
		}
	}
	if !strings.Contains(w.Body.String(), `"mttr_seconds_median":null`) {
		t.Errorf("mttr must be JSON null: %s", w.Body)
	}
}

func TestOverview_CountsAndOpen(t *testing.T) {
	e := newProductEnv(t)
	e.seedOneOfEachState()
	e.diagnosed("shop", "second-fix", 15, "crash_loop") // another no_action
	o := decode[overviewJSON](t, e.asViewer("GET", "/overview", nil))
	want := map[string]int{"diagnosing": 1, "no_action": 2, "awaiting_approval": 1, "denied": 1, "executing": 1, "resolved": 1, "unresolved": 1}
	for s, n := range want {
		if o.CountsByState[s] != n {
			t.Errorf("%s = %d, want %d", s, o.CountsByState[s], n)
		}
	}
	// open = everything that is not resolved, denied or no_action.
	if o.Open != 4 {
		t.Errorf("open = %d, want 4 (diagnosing, awaiting, executing, unresolved)", o.Open)
	}
}

func TestOverview_WindowsFilterTheMTTR(t *testing.T) {
	e := newProductEnv(t)
	ctx := context.Background()
	now := e.clock.Now()
	resolveAfter := func(name string, firstSeenAgo, took time.Duration) {
		first := now.Add(-firstSeenAgo)
		id, err := e.st.CreatePendingIncident(ctx, "shop", "Deployment", name, first, first)
		e.mustDo(err)
		e.mustDo(e.st.RecordDiagnosis(ctx, id, "crash_loop"))
		a := e.action(id, "rollout_restart", false)
		e.mustDo(e.st.MarkExecuted(ctx, a))
		e.mustDo(e.st.MarkVerified(ctx, a, "resolved"))
		act := e.st.Actions[a]
		verified := first.Add(took)
		act.VerifiedAt = &verified
		e.st.Actions[a] = act
	}
	resolveAfter("recent", 2*time.Hour, 20*time.Second)
	resolveAfter("three-days", 3*24*time.Hour, 60*time.Second)
	resolveAfter("twenty-days", 20*24*time.Hour, 100*time.Second)
	resolveAfter("ancient", 60*24*time.Hour, 500*time.Second)

	cases := []struct {
		query, window string
		median        float64
	}{
		{"?window=24h", "24h", 20},
		{"", "7d", 40},
		{"?window=7d", "7d", 40},
		{"?window=30d", "30d", 60},
	}
	for _, tc := range cases {
		w := e.asViewer("GET", "/overview"+tc.query, nil)
		mustStatus(t, w, http.StatusOK)
		o := decode[overviewJSON](t, w)
		if o.Window != tc.window {
			t.Errorf("%q: window = %q", tc.query, o.Window)
		}
		if o.MTTR == nil || *o.MTTR != tc.median {
			t.Errorf("%q: mttr = %v, want %v", tc.query, o.MTTR, tc.median)
		}
		// Counts cover every incident, not only the window.
		if o.CountsByState["resolved"] != 4 {
			t.Errorf("%q: resolved = %d, want all 4", tc.query, o.CountsByState["resolved"])
		}
	}
}

func TestOverview_InvalidWindowIs400(t *testing.T) {
	e := newProductEnv(t)
	for _, q := range []string{"?window=1h", "?window=7D", "?window=", "?window=90d", "?window=7d%20", "?window=1y", "?window=all"} {
		w := e.asViewer("GET", "/overview"+q, nil)
		if q == "?window=" {
			// An empty value is "not given": the default applies.
			mustStatus(t, w, http.StatusOK)
			continue
		}
		wantError(t, w, http.StatusBadRequest, "invalid_window")
		if m := decode[errBody](t, w).Error.Message; !strings.Contains(m, "24h") {
			t.Errorf("message %q does not list the valid windows", m)
		}
	}
}

func TestOverview_ReadableByAnyRole(t *testing.T) {
	e := newProductEnv(t)
	mustStatus(t, e.asAdmin("GET", "/overview", nil), http.StatusOK)
	mustStatus(t, e.asViewer("GET", "/overview", nil), http.StatusOK)
	wantError(t, e.do("GET", "/overview", nil), http.StatusUnauthorized, "unauthenticated")
}
