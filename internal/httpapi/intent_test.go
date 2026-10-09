package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
)

// gatedFixture swaps in an activity gate with 1 ms deadlines.
func gatedFixture(t *testing.T) (*apiFixture, *activity.Gate) {
	t.Helper()
	fixture := newAPIFixture(t, nil)
	gate := activity.New(activity.Config{StartupGrace: time.Millisecond, IdleTimeout: time.Millisecond, Recheck: time.Millisecond})
	gate.SetReady()
	fixture.server.gate = gate
	return fixture, gate
}

func errorCode(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var document struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decodeResponse(t, response, &document)
	return document.Error.Code
}

func TestIntentHeaderValidation(t *testing.T) {
	fixture, _ := gatedFixture(t)
	operator, _ := bootstrapOperator(t, fixture, true)
	for name, values := range map[string][]string{
		"unknown":  {"maybe"},
		"empty":    {""},
		"repeated": {"use", "use"},
		"case":     {"Use"},
	} {
		request := httptest.NewRequest(http.MethodGet, "/v1/members", nil)
		request.Header.Set("Authorization", "Teamup "+operator)
		for _, value := range values {
			request.Header.Add(activity.IntentHeader, value)
		}
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || errorCode(t, response) != "invalid_request" {
			t.Errorf("%s: status=%d body=%s", name, response.Code, response.Body)
		}
	}
	use := map[string]string{activity.IntentHeader: activity.IntentUse}
	if response := fixture.request(http.MethodGet, "/v1/events", "", operator, use); response.Code != http.StatusBadRequest {
		t.Errorf("use on the event stream: status=%d", response.Code)
	}
	passive := map[string]string{activity.IntentHeader: activity.IntentPassive}
	if response := fixture.request(http.MethodPost, "/v1/activity", "", "", passive); response.Code != http.StatusBadRequest {
		t.Errorf("passive activity: status=%d", response.Code)
	}
	if response := fixture.request(http.MethodPost, "/v1/activity", `{}`, "", nil); response.Code != http.StatusBadRequest {
		t.Errorf("activity with a body: status=%d", response.Code)
	}
}

func TestUseMovesLastUseAndPassiveDoesNot(t *testing.T) {
	fixture, gate := gatedFixture(t)
	operator, _ := bootstrapOperator(t, fixture, true) // missing header: a use
	afterBootstrap := gate.Snapshot()
	if afterBootstrap.Phase != activity.PhaseActive || afterBootstrap.LastUse.IsZero() {
		t.Fatalf("bootstrap was not a use: %+v", afterBootstrap)
	}
	time.Sleep(2 * time.Millisecond)
	passive := map[string]string{activity.IntentHeader: activity.IntentPassive}
	if response := fixture.request(http.MethodPost, "/v1/session:heartbeat", "", operator, passive); response.Code != http.StatusOK {
		t.Fatalf("passive heartbeat: %d %s", response.Code, response.Body)
	}
	if got := gate.Snapshot().LastUse; !got.Equal(afterBootstrap.LastUse) {
		t.Fatal("a passive request moved last use")
	}
	if response := fixture.request(http.MethodPost, "/v1/activity", "", "", nil); response.Code != http.StatusNoContent {
		t.Fatalf("activity: %d %s", response.Code, response.Body)
	}
	if got := gate.Snapshot().LastUse; !got.After(afterBootstrap.LastUse) {
		t.Fatal("activity did not move last use")
	}
}

func TestDrainingGateRefusesUseBeforeHandlerButNotPassive(t *testing.T) {
	fixture, gate := gatedFixture(t)
	operator, _ := bootstrapOperator(t, fixture, true)
	time.Sleep(2 * time.Millisecond)
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(activity.HoldCounts{}, nil) {
		t.Fatal("gate did not drain")
	}
	response := fixture.request(http.MethodPost, "/v1/channels", `{"name":"after drain"}`, operator,
		map[string]string{"Idempotency-Key": "after-drain"})
	if response.Code != http.StatusServiceUnavailable || errorCode(t, response) != "not_admitted_draining" {
		t.Fatalf("use after drain: %d %s", response.Code, response.Body)
	}
	channels := fixture.request(http.MethodGet, "/v1/channels", "", operator,
		map[string]string{activity.IntentHeader: activity.IntentPassive})
	if channels.Code != http.StatusOK {
		t.Fatalf("passive read after gate drain: %d %s", channels.Code, channels.Body)
	}
	var page struct {
		Channels []struct {
			Name string `json:"name"`
		} `json:"channels"`
	}
	decodeResponse(t, channels, &page)
	for _, channel := range page.Channels {
		if channel.Name == "after drain" {
			t.Fatal("the refused use reached its handler")
		}
	}
}

func TestUseWaitsForCloseDecision(t *testing.T) {
	fixture, gate := gatedFixture(t)
	time.Sleep(2 * time.Millisecond)
	closing, ok := gate.TryClose()
	if !ok {
		t.Fatal("gate did not close")
	}
	done := make(chan int, 1)
	go func() {
		done <- fixture.request(http.MethodPost, "/v1/activity", "", "", nil).Code
	}()
	select {
	case code := <-done:
		t.Fatalf("use was admitted while closing: %d", code)
	case <-time.After(20 * time.Millisecond):
	}
	closing.Decide(activity.HoldCounts{ManagerWork: 1}, nil)
	if code := <-done; code != http.StatusNoContent {
		t.Fatalf("use after the gate reopened: %d", code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := gate.AdmitUse(ctx); err != nil {
		t.Fatal(err)
	}
}

// A syntactically valid use attempt counts once the gate admits it, even if it
// then fails authentication. A passive attempt, a rejected header and a gate
// refusal never count. None of them gains room access.
func TestInvalidSessionUseCountsButGrantsNothing(t *testing.T) {
	fixture, gate := gatedFixture(t)
	bogus := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if response := fixture.request(http.MethodGet, "/v1/members", "", bogus,
		map[string]string{activity.IntentHeader: activity.IntentPassive}); response.Code != http.StatusUnauthorized {
		t.Fatalf("passive invalid session: %d %s", response.Code, response.Body)
	}
	if !gate.Snapshot().LastUse.IsZero() {
		t.Fatal("a passive attempt counted as a use")
	}
	if response := fixture.request(http.MethodGet, "/v1/members", "", bogus,
		map[string]string{activity.IntentHeader: "bogus"}); response.Code != http.StatusBadRequest {
		t.Fatalf("bad header: %d", response.Code)
	}
	if !gate.Snapshot().LastUse.IsZero() {
		t.Fatal("a rejected header counted as a use")
	}
	if response := fixture.request(http.MethodGet, "/v1/members", "", bogus,
		map[string]string{activity.IntentHeader: activity.IntentUse}); response.Code != http.StatusUnauthorized {
		t.Fatalf("use invalid session: %d %s", response.Code, response.Body)
	}
	if gate.Snapshot().LastUse.IsZero() {
		t.Fatal("an admitted use attempt did not count")
	}
}

func TestFinalizingRoutesAreNeverAUse(t *testing.T) {
	fixture, gate := gatedFixture(t)
	operator, _ := bootstrapOperator(t, fixture, true)
	before := gate.Snapshot().LastUse
	time.Sleep(2 * time.Millisecond)
	// No header and an explicit use header: both stay passive here.
	for _, headers := range []map[string]string{nil, {activity.IntentHeader: activity.IntentUse}} {
		if response := fixture.request(http.MethodPost, "/v1/session:heartbeat", "", operator, headers); response.Code != http.StatusOK {
			t.Fatalf("heartbeat: %d %s", response.Code, response.Body)
		}
	}
	if got := gate.Snapshot().LastUse; !got.Equal(before) {
		t.Fatal("a heartbeat counted as a use")
	}
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(activity.HoldCounts{}, nil) {
		t.Fatal("gate did not drain")
	}
	if response := fixture.request(http.MethodPost, "/v1/session:heartbeat", "", operator, nil); response.Code == http.StatusServiceUnavailable &&
		errorCode(t, response) == "not_admitted_draining" {
		t.Fatal("the gate refused a heartbeat during drain")
	}
}
