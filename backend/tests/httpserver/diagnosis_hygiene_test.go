// backend/tests/httpserver/diagnosis_hygiene_test.go
package httpserver_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"sre-platform/backend/internal/slackapproval"
	"sre-platform/backend/internal/store"
)

func postDiagnosis(t *testing.T, receiver *fakeDiagnosisReceiver, body string) *httptest.ResponseRecorder {
	t.Helper()
	slackClient := slackapproval.NewClient("xoxb-test", "#sre-approvals", "signing-secret", http.DefaultClient)
	router := newTestRouter(slackClient, store.NewMemoryStore(), receiver)
	req := httptest.NewRequest(http.MethodPost, "/internal/incidents/incident-1/diagnosis", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testDiagnosisToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// failure_mode is model text that ends up in Slack: it is cut to 80 runes and
// stripped of control characters, never rejected.
func TestNewRouter_DiagnosisCallback_FailureModeIsCappedAndCleaned(t *testing.T) {
	receiver := &fakeDiagnosisReceiver{}
	long := "Crash\x00Loop\x1b[31m\nBackOff " + strings.Repeat("é", 5000)
	raw, _ := json.Marshal(map[string]any{"failure_mode": long, "recommended_action": "restart_pod", "confidence": 0.9})

	rec := postDiagnosis(t, receiver, string(raw))

	if rec.Code != http.StatusOK || receiver.calls != 1 {
		t.Fatalf("a long failure_mode must be truncated, not rejected: status %d, calls %d", rec.Code, receiver.calls)
	}
	got := receiver.diag.FailureMode
	if n := utf8.RuneCountInString(got); n > 80 {
		t.Errorf("failure_mode has %d runes, want at most 80", n)
	}
	if strings.ContainsAny(got, "\x00\x1b\n") || !utf8.ValidString(got) {
		t.Errorf("control characters or broken UTF-8 survived: %q", got)
	}
	if !strings.HasPrefix(got, "CrashLoop") {
		t.Errorf("the useful start of failure_mode was lost: %q", got)
	}
}

func TestNewRouter_DiagnosisCallback_ShortFailureModeIsUnchanged(t *testing.T) {
	receiver := &fakeDiagnosisReceiver{}
	postDiagnosis(t, receiver, `{"failure_mode":"CrashLoopBackOff","recommended_action":"restart_pod","confidence":0.9}`)
	if receiver.diag.FailureMode != "CrashLoopBackOff" {
		t.Errorf("failure_mode = %q, want it unchanged", receiver.diag.FailureMode)
	}
}

func TestNewRouter_DiagnosisCallback_OversizedBodyIsRefusedAndNothingIsProcessed(t *testing.T) {
	receiver := &fakeDiagnosisReceiver{}
	body := `{"failure_mode":"CrashLoopBackOff","recommended_action":"restart_pod","confidence":0.9,"summary":"` + strings.Repeat("x", 2<<20) + `"}`

	rec := postDiagnosis(t, receiver, body)

	if rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("an oversized body must get a 4xx, got %d", rec.Code)
	}
	if receiver.calls != 0 {
		t.Fatalf("nothing may be processed for an oversized body, got %d calls", receiver.calls)
	}
}
