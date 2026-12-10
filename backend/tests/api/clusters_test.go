package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sre-platform/backend/internal/store"
)

type clusterJSON struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Environment   string  `json:"environment"`
	Mode          string  `json:"mode"`
	Status        string  `json:"status"`
	K8sVersion    string  `json:"k8s_version"`
	NodeCount     *int    `json:"node_count"`
	LastSeen      *string `json:"last_seen"`
	CreatedAt     string  `json:"created_at"`
	DataAvailable bool    `json:"data_available"`
}

var clusterKeys = []string{"id", "name", "environment", "mode", "status", "k8s_version", "node_count", "last_seen", "created_at", "data_available"}

type createdJSON struct {
	Cluster    clusterJSON `json:"cluster"`
	AgentToken string      `json:"agent_token"`
}

func (e *productEnv) createCluster(name, env string) createdJSON {
	e.t.Helper()
	w := e.asAdmin("POST", "/clusters", map[string]string{"name": name, "environment": env})
	mustStatus(e.t, w, http.StatusCreated)
	return decode[createdJSON](e.t, w)
}

func (e *productEnv) seedInCluster(name string) store.Cluster {
	e.t.Helper()
	c, err := e.st.UpsertInClusterCluster(context.Background(), name)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func TestClusters_CreateReturnsTheTokenOnceWithTheContractShape(t *testing.T) {
	e := newProductEnv(t)
	w := e.asAdmin("POST", "/clusters", map[string]string{"name": "prod-eu", "environment": "production"})
	mustStatus(t, w, http.StatusCreated)
	wantKeys(t, "create response", w.Body.Bytes(), "cluster", "agent_token")
	wantKeys(t, "cluster", rawObject(t, w.Body.Bytes())["cluster"], clusterKeys...)

	got := decode[createdJSON](t, w)
	c := got.Cluster
	if c.ID == "" || c.Name != "prod-eu" || c.Environment != "production" || c.Mode != "agent" || c.Status != "pending" {
		t.Fatalf("cluster = %+v", c)
	}
	if c.DataAvailable || c.NodeCount != nil || c.LastSeen != nil || c.K8sVersion != "" {
		t.Fatalf("a brand-new agent cluster has no data yet: %+v", c)
	}
	if _, err := time.Parse(time.RFC3339, c.CreatedAt); err != nil || !strings.HasSuffix(c.CreatedAt, "Z") {
		t.Fatalf("created_at %q is not RFC 3339 UTC", c.CreatedAt)
	}
	raw, err := base64.RawURLEncoding.DecodeString(got.AgentToken)
	if err != nil || len(raw) != 32 {
		t.Fatalf("agent_token %q: %d bytes, err %v; want 32 random bytes as base64url", got.AgentToken, len(raw), err)
	}
}

func TestClusters_StoreHoldsOnlyTheTokenHash(t *testing.T) {
	e := newProductEnv(t)
	got := e.createCluster("prod-eu", "production")
	stored, err := e.st.ClusterByID(context.Background(), got.Cluster.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(got.AgentToken))
	if string(stored.AgentTokenHash) != string(want[:]) {
		t.Fatalf("stored hash is not sha256(token)")
	}
	if strings.Contains(fmt.Sprintf("%+v", stored), got.AgentToken) {
		t.Fatal("the store row contains the token itself")
	}
	// The token authenticates a heartbeat: it is the one the hash was made from.
	w := e.do("POST", "/agent/v1/heartbeat", map[string]any{"k8s_version": "v1.30.0", "node_count": 1},
		withHeader("Authorization", "Bearer "+got.AgentToken), withOrigin(""))
	mustStatus(t, w, http.StatusNoContent)
}

func TestClusters_TokenIsNeverShownAgain(t *testing.T) {
	e := newProductEnv(t)
	got := e.createCluster("prod-eu", "production")
	for _, path := range []string{"/clusters", "/clusters/" + got.Cluster.ID} {
		for _, who := range []func(string, string, any, ...reqOpt) *httptest.ResponseRecorder{e.asAdmin, e.asViewer} {
			w := who("GET", path, nil)
			mustStatus(t, w, http.StatusOK)
			body := w.Body.String()
			if strings.Contains(body, got.AgentToken) || strings.Contains(body, "agent_token") || strings.Contains(strings.ToLower(body), "hash") {
				t.Errorf("GET %s leaks the token or its hash: %s", path, body)
			}
		}
	}
}

func TestClusters_ListIsABareArrayInClusterFirst(t *testing.T) {
	e := newProductEnv(t)
	e.createCluster("zeta", "staging")
	e.createCluster("alpha", "development")
	local := e.seedInCluster("kind-sage")

	w := e.asViewer("GET", "/clusters", nil)
	mustStatus(t, w, http.StatusOK)
	if !strings.HasPrefix(strings.TrimSpace(w.Body.String()), "[") {
		t.Fatalf("list must be a bare array: %s", w.Body)
	}
	var list []json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list) != 3 {
		t.Fatalf("list = %s (%v)", w.Body, err)
	}
	for i, item := range list {
		wantKeys(t, fmt.Sprintf("list[%d]", i), item, clusterKeys...)
	}
	clusters := decode[[]clusterJSON](t, w)
	if clusters[0].ID != local.ID || clusters[1].Name != "alpha" || clusters[2].Name != "zeta" {
		t.Fatalf("order = %s, %s, %s", clusters[0].Name, clusters[1].Name, clusters[2].Name)
	}
}

func TestClusters_ListIsAnEmptyArrayNotNull(t *testing.T) {
	e := newProductEnv(t)
	w := e.asViewer("GET", "/clusters", nil)
	mustStatus(t, w, http.StatusOK)
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("empty list = %q, want []", w.Body)
	}
}

func TestClusters_InClusterRowReportsDataAvailableAndHealth(t *testing.T) {
	e := newProductEnv(t)
	local := e.seedInCluster("kind-sage")
	seen := time.Date(2026, 11, 12, 8, 30, 0, 0, time.UTC)
	if err := e.st.UpdateClusterHealth(context.Background(), local.ID, "connected", "v1.30.2", 3, seen); err != nil {
		t.Fatal(err)
	}
	other := e.createCluster("edge", "staging")

	w := e.asViewer("GET", "/clusters/"+local.ID, nil)
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "cluster", w.Body.Bytes(), clusterKeys...)
	c := decode[clusterJSON](t, w)
	if !c.DataAvailable || c.Mode != "in_cluster" || c.Status != "connected" || c.K8sVersion != "v1.30.2" ||
		c.NodeCount == nil || *c.NodeCount != 3 || c.LastSeen == nil {
		t.Fatalf("in-cluster = %+v", c)
	}
	if ls, err := time.Parse(time.RFC3339, *c.LastSeen); err != nil || !ls.Equal(seen) || !strings.HasSuffix(*c.LastSeen, "Z") {
		t.Fatalf("last_seen %q", *c.LastSeen)
	}
	if o := decode[clusterJSON](t, e.asViewer("GET", "/clusters/"+other.Cluster.ID, nil)); o.DataAvailable {
		t.Fatal("an agent cluster must not claim data is available")
	}
}

func TestClusters_GetUnknownIs404(t *testing.T) {
	e := newProductEnv(t)
	for _, id := range []string{"nope", strings.Repeat("a", 500), "%00", "../x"} {
		wantError(t, e.asViewer("GET", "/clusters/"+id, nil), http.StatusNotFound, "not_found")
	}
}

func TestClusters_CreateValidation(t *testing.T) {
	e := newProductEnv(t)
	tests := []struct {
		name string
		body any
		code string
	}{
		{"empty name", map[string]string{"name": "", "environment": "staging"}, "invalid_name"},
		{"one character", map[string]string{"name": "a", "environment": "staging"}, "invalid_name"},
		{"64 characters", map[string]string{"name": strings.Repeat("a", 64), "environment": "staging"}, "invalid_name"},
		{"leading space", map[string]string{"name": " prod", "environment": "staging"}, "invalid_name"},
		{"leading dash", map[string]string{"name": "-prod", "environment": "staging"}, "invalid_name"},
		{"slash", map[string]string{"name": "pr/od", "environment": "staging"}, "invalid_name"},
		{"angle brackets", map[string]string{"name": "<b>prod</b>", "environment": "staging"}, "invalid_name"},
		{"newline", map[string]string{"name": "pr\nod", "environment": "staging"}, "invalid_name"},
		{"non-ascii", map[string]string{"name": "prod-é", "environment": "staging"}, "invalid_name"},
		{"missing name", map[string]string{"environment": "staging"}, "invalid_name"},
		{"unknown environment", map[string]string{"name": "prod", "environment": "qa"}, "invalid_environment"},
		{"wrong case environment", map[string]string{"name": "prod", "environment": "Production"}, "invalid_environment"},
		{"empty environment", map[string]string{"name": "prod", "environment": ""}, "invalid_environment"},
		{"missing environment", map[string]string{"name": "prod"}, "invalid_environment"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := e.asAdmin("POST", "/clusters", tc.body)
			wantError(t, w, http.StatusBadRequest, tc.code)
			field := strings.TrimPrefix(tc.code, "invalid_")
			if m := decode[errBody](t, w).Error.Message; !strings.Contains(m, field) {
				t.Errorf("message %q does not name the field %q", m, field)
			}
		})
	}
	if list, _ := e.st.ListClusters(context.Background()); len(list) != 0 {
		t.Fatalf("a rejected request created %d clusters", len(list))
	}
}

func TestClusters_CreateAcceptsBoundaryNames(t *testing.T) {
	e := newProductEnv(t)
	for _, name := range []string{"ab", "A1", strings.Repeat("a", 63), "prod eu-1.a_b", "9lives"} {
		w := e.asAdmin("POST", "/clusters", map[string]string{"name": name, "environment": "development"})
		if w.Code != http.StatusCreated {
			t.Errorf("name %q: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestClusters_CreateBodyIsStrict(t *testing.T) {
	e := newProductEnv(t)
	for name, body := range map[string]any{
		"unknown field": `{"name":"prod","environment":"staging","mode":"in_cluster"}`,
		"not json":      `name=prod`,
		"empty body":    nil,
		"wrong type":    `{"name":5,"environment":"staging"}`,
	} {
		w := e.asAdmin("POST", "/clusters", body)
		if w.Code != http.StatusBadRequest && w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

func TestClusters_DuplicateNameIs409(t *testing.T) {
	e := newProductEnv(t)
	e.createCluster("prod-eu", "production")
	wantError(t, e.asAdmin("POST", "/clusters", map[string]string{"name": "prod-eu", "environment": "staging"}), http.StatusConflict, "cluster_exists")
	// The in-cluster name is taken too.
	e.seedInCluster("kind-sage")
	wantError(t, e.asAdmin("POST", "/clusters", map[string]string{"name": "kind-sage", "environment": "staging"}), http.StatusConflict, "cluster_exists")
}

func TestClusters_RotateTokenReplacesTheOldOne(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("prod-eu", "production")
	hb := func(token string) int {
		return e.do("POST", "/agent/v1/heartbeat", map[string]any{"k8s_version": "v1", "node_count": 1},
			withHeader("Authorization", "Bearer "+token), withOrigin("")).Code
	}
	w := e.asAdmin("POST", "/clusters/"+c.Cluster.ID+"/rotate-token", nil)
	mustStatus(t, w, http.StatusOK)
	wantKeys(t, "rotate response", w.Body.Bytes(), "agent_token")
	newToken := decode[struct {
		AgentToken string `json:"agent_token"`
	}](t, w).AgentToken
	if raw, err := base64.RawURLEncoding.DecodeString(newToken); err != nil || len(raw) != 32 || newToken == c.AgentToken {
		t.Fatalf("new token %q (old %q): %v", newToken, c.AgentToken, err)
	}
	if got := hb(c.AgentToken); got != http.StatusUnauthorized {
		t.Fatalf("old token after rotation = %d", got)
	}
	if got := hb(newToken); got != http.StatusNoContent {
		t.Fatalf("new token = %d", got)
	}
	stored, _ := e.st.ClusterByID(context.Background(), c.Cluster.ID)
	if want := sha256.Sum256([]byte(newToken)); string(stored.AgentTokenHash) != string(want[:]) {
		t.Fatal("stored hash is not sha256 of the new token")
	}
}

func TestClusters_RotateAndDeleteRefuseTheInClusterRow(t *testing.T) {
	e := newProductEnv(t)
	local := e.seedInCluster("kind-sage")
	wantError(t, e.asAdmin("POST", "/clusters/"+local.ID+"/rotate-token", nil), http.StatusBadRequest, "in_cluster_fixed")
	wantError(t, e.asAdmin("DELETE", "/clusters/"+local.ID, nil), http.StatusBadRequest, "in_cluster_fixed")
	if _, err := e.st.ClusterByID(context.Background(), local.ID); err != nil {
		t.Fatalf("the in-cluster row was removed: %v", err)
	}
	if n := len(auditRows(e.env, "cluster_token_rotated")) + len(auditRows(e.env, "cluster_deleted")); n != 0 {
		t.Fatalf("%d audit rows for refused operations", n)
	}
}

func TestClusters_RotateAndDeleteUnknownAre404(t *testing.T) {
	e := newProductEnv(t)
	wantError(t, e.asAdmin("POST", "/clusters/nope/rotate-token", nil), http.StatusNotFound, "not_found")
	wantError(t, e.asAdmin("DELETE", "/clusters/nope", nil), http.StatusNotFound, "not_found")
}

func TestClusters_DeleteRemovesTheClusterAndItsToken(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("prod-eu", "production")
	w := e.asAdmin("DELETE", "/clusters/"+c.Cluster.ID, nil)
	mustStatus(t, w, http.StatusNoContent)
	if w.Body.Len() != 0 {
		t.Fatalf("204 with a body: %q", w.Body)
	}
	wantError(t, e.asViewer("GET", "/clusters/"+c.Cluster.ID, nil), http.StatusNotFound, "not_found")
	hb := e.do("POST", "/agent/v1/heartbeat", map[string]any{"k8s_version": "v1", "node_count": 1},
		withHeader("Authorization", "Bearer "+c.AgentToken), withOrigin(""))
	mustStatus(t, hb, http.StatusUnauthorized)
	wantError(t, e.asAdmin("DELETE", "/clusters/"+c.Cluster.ID, nil), http.StatusNotFound, "not_found")
}

func TestClusters_RolesViewerCanReadButNotWrite(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("prod-eu", "production")
	mustStatus(t, e.asViewer("GET", "/clusters", nil), http.StatusOK)
	mustStatus(t, e.asViewer("GET", "/clusters/"+c.Cluster.ID, nil), http.StatusOK)
	wantError(t, e.asViewer("POST", "/clusters", map[string]string{"name": "x1", "environment": "staging"}), http.StatusForbidden, "forbidden")
	wantError(t, e.asViewer("POST", "/clusters/"+c.Cluster.ID+"/rotate-token", nil), http.StatusForbidden, "forbidden")
	wantError(t, e.asViewer("DELETE", "/clusters/"+c.Cluster.ID, nil), http.StatusForbidden, "forbidden")
	if list, _ := e.st.ListClusters(context.Background()); len(list) != 1 {
		t.Fatalf("viewer changed the cluster set: %d clusters", len(list))
	}
}

func TestClusters_MutationsNeedACSRFOrigin(t *testing.T) {
	e := newProductEnv(t)
	w := e.asAdmin("POST", "/clusters", map[string]string{"name": "prod-eu", "environment": "production"}, withOrigin("https://evil.example"))
	wantError(t, w, http.StatusForbidden, "csrf_rejected")
}

func TestClusters_MutationsAreAuditedWithTheActorAndNeverTheToken(t *testing.T) {
	e := newProductEnv(t)
	c := e.createCluster("prod-eu", "production")
	rot := e.asAdmin("POST", "/clusters/"+c.Cluster.ID+"/rotate-token", nil)
	mustStatus(t, rot, http.StatusOK)
	rotated := decode[struct {
		AgentToken string `json:"agent_token"`
	}](t, rot).AgentToken
	mustStatus(t, e.asAdmin("DELETE", "/clusters/"+c.Cluster.ID, nil), http.StatusNoContent)

	for _, event := range []string{"cluster_created", "cluster_token_rotated", "cluster_deleted"} {
		rows := auditRows(e.env, event)
		if len(rows) != 1 {
			t.Fatalf("%s: %d audit rows, want 1", event, len(rows))
		}
		if rows[0]["actor"] != e.adminUser.ID {
			t.Errorf("%s actor = %v, want the admin's user id %s", event, rows[0]["actor"], e.adminUser.ID)
		}
		detail := rows[0]["detail"].(map[string]any)
		if detail["cluster_id"] != c.Cluster.ID || detail["name"] != "prod-eu" || len(detail) != 2 {
			t.Errorf("%s detail = %v, want exactly {cluster_id, name}", event, detail)
		}
	}
	all := fmt.Sprintf("%v", e.st.AuditEntries)
	for _, secret := range []string{c.AgentToken, rotated} {
		if strings.Contains(all, secret) {
			t.Fatal("an agent token reached the audit log")
		}
	}
}

func TestClusters_RefusedOperationsWriteNoAudit(t *testing.T) {
	e := newProductEnv(t)
	e.asAdmin("POST", "/clusters", map[string]string{"name": "x", "environment": "staging"})
	e.asViewer("POST", "/clusters", map[string]string{"name": "xx", "environment": "staging"})
	e.asAdmin("DELETE", "/clusters/nope", nil)
	if n := len(e.st.AuditEntries); n != 0 {
		t.Fatalf("%d audit rows after only refused operations", n)
	}
}
