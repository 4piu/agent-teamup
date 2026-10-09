package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/evidence"
)

// seedReportGrant creates a test-owned invocation admission (the real table
// name; P2 owns the production table) and issues a grant for it. There is no
// public issuer in P0.
func seedReportGrant(t *testing.T, fixture *apiFixture, admissionID string) evidence.Secret {
	t.Helper()
	db := fixture.store.DB()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS invocations (
    invocation_id TEXT PRIMARY KEY, member_id TEXT NOT NULL, member_epoch INTEGER NOT NULL,
    generation INTEGER NOT NULL, correlation TEXT NOT NULL) STRICT`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO invocations VALUES(?, 'mem_00000000000000000000000000', 1, 1, 'corr')`, admissionID); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() //nolint:errcheck
	_, secret, err := evidence.Issue(context.Background(), tx, evidence.KindInvocation, admissionID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return secret
}

func grantHeader(value string) map[string]string {
	return map[string]string{"Authorization": GrantAuthorizationScheme + " " + value}
}

func assertErrorCode(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	body := response.Body.String()
	if response.Code != status {
		t.Fatalf("status = %d, want %d; body=%s", response.Code, status, body)
	}
	var document struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &document); err != nil || document.Error.Code != code {
		t.Fatalf("error code = %q (%v), want %q; body=%s", document.Error.Code, err, code, body)
	}
}

// Test 16: the evidence route's authentication and its P0 refusal.
func TestEvidenceRouteAuthenticatesOnlyReportGrants(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, fixture, true)
	db := fixture.store.DB()
	var eventsBefore int
	if err := db.QueryRow("SELECT count(*) FROM durable_events").Scan(&eventsBefore); err != nil {
		t.Fatal(err)
	}

	unauthenticated := []struct {
		name    string
		handle  string
		headers map[string]string
	}{
		{name: "missing grant"},
		{name: "session credential", handle: operator},
		{name: "session handle under the grant scheme", headers: grantHeader(operator)},
		{name: "malformed grant", headers: grantHeader("tgr_short")},
		{name: "unknown grant", headers: grantHeader("tgr_" + strings.Repeat("A", 43))},
	}
	for _, tc := range unauthenticated {
		t.Run(tc.name, func(t *testing.T) {
			response := fixture.request(http.MethodPost, "/v1/evidence", `{}`, tc.handle, tc.headers)
			assertErrorCode(t, response, http.StatusUnauthorized, "unauthenticated")
		})
	}

	secret := seedReportGrant(t, fixture, "inv_http")
	response := fixture.request(http.MethodPost, "/v1/evidence", `{"outcome":"accepted"}`, "", grantHeader(secret.Value()))
	assertErrorCode(t, response, http.StatusConflict, "grant_admission_unavailable")
	if strings.Contains(response.Body.String(), secret.Value()) {
		t.Fatal("response echoes the grant secret")
	}

	response = fixture.request(http.MethodPost, "/v1/evidence", `{"outcome":`, "", grantHeader(secret.Value()))
	assertErrorCode(t, response, http.StatusBadRequest, "invalid_request")
	response = fixture.request(http.MethodPost, "/v1/evidence", `null`, "", grantHeader(secret.Value()))
	assertErrorCode(t, response, http.StatusBadRequest, "invalid_request")
	oversized := `{"padding":"` + strings.Repeat("x", maxRequestBodyBytes) + `"}`
	response = fixture.request(http.MethodPost, "/v1/evidence", oversized, "", grantHeader(secret.Value()))
	assertErrorCode(t, response, http.StatusRequestEntityTooLarge, "content_too_large")

	// A grant authenticates no other route.
	response = fixture.request(http.MethodGet, "/v1/members", "", "", grantHeader(secret.Value()))
	assertErrorCode(t, response, http.StatusUnauthorized, "unauthenticated")

	// A retired grant is unauthenticated.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := evidence.RetireAdmission(context.Background(), tx, evidence.KindInvocation, "inv_http", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	response = fixture.request(http.MethodPost, "/v1/evidence", `{}`, "", grantHeader(secret.Value()))
	assertErrorCode(t, response, http.StatusUnauthorized, "unauthenticated")

	// P0 writes no evidence.
	var eventsAfter int
	if err := db.QueryRow("SELECT count(*) FROM durable_events").Scan(&eventsAfter); err != nil {
		t.Fatal(err)
	}
	if eventsAfter != eventsBefore {
		t.Fatalf("durable events changed from %d to %d", eventsBefore, eventsAfter)
	}
}
