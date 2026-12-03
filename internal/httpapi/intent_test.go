package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/activity"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

// gatedFixture swaps in an activity gate with 1 ms deadlines.
func gatedFixture(t *testing.T) (*apiFixture, *activity.Gate) {
	t.Helper()
	fixture := newAPIFixture(t, nil)
	gate := activity.New(activity.Config{IdleTimeout: time.Millisecond, Recheck: time.Millisecond})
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
		request.Header.Set("Authorization", session.AuthorizationScheme+" "+operator)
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
	if response := fixture.request(http.MethodPost, "/v1/activity", "", "", passive); response.Code != http.StatusNoContent {
		t.Errorf("passive activity: status=%d", response.Code)
	}
	if response := fixture.request(http.MethodPost, "/v1/activity", `{}`, "", nil); response.Code != http.StatusBadRequest {
		t.Errorf("activity with a body: status=%d", response.Code)
	}
}

func TestUseMovesLastUseAndPassiveDoesNot(t *testing.T) {
	fixture, gate := gatedFixture(t)
	ready := gate.Snapshot().LastUse
	operator, _ := bootstrapOperator(t, fixture, true)
	if !gate.Snapshot().LastUse.Equal(ready) {
		t.Fatal("unauthenticated bootstrap counted as activity")
	}
	fixture.request(http.MethodGet, "/v1/members", "", operator, nil)
	afterBootstrap := gate.Snapshot()
	if afterBootstrap.Phase != activity.PhaseActive || !afterBootstrap.LastUse.After(ready) {
		t.Fatalf("authenticated request was not a use: %+v", afterBootstrap)
	}
	time.Sleep(2 * time.Millisecond)
	passive := map[string]string{activity.IntentHeader: activity.IntentPassive}
	if response := fixture.request(http.MethodPost, "/v1/session:heartbeat", "", operator, passive); response.Code != http.StatusOK {
		t.Fatalf("passive heartbeat: %d %s", response.Code, response.Body)
	}
	if got := gate.Snapshot().LastUse; !got.Equal(afterBootstrap.LastUse) {
		t.Fatal("a passive request moved last use")
	}
	if response := fixture.request(http.MethodPost, "/v1/activity", "", operator, nil); response.Code != http.StatusNoContent {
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
	operator, _ := bootstrapOperator(t, fixture, true)
	time.Sleep(2 * time.Millisecond)
	closing, ok := gate.TryClose()
	if !ok {
		t.Fatal("gate did not close")
	}
	done := make(chan int, 1)
	go func() {
		done <- fixture.request(http.MethodPost, "/v1/activity", "", operator, nil).Code
	}()
	select {
	case code := <-done:
		t.Fatalf("use was admitted while closing: %d", code)
	case <-time.After(20 * time.Millisecond):
	}
	closing.Decide(activity.HoldCounts{Fixture: 1}, nil)
	if code := <-done; code != http.StatusNoContent {
		t.Fatalf("use after the gate reopened: %d", code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := gate.AdmitUse(ctx); err != nil {
		t.Fatal(err)
	}
}

// Invalid credentials remain passive and never gain room access.
func TestInvalidSessionUseIsPassiveAndGrantsNothing(t *testing.T) {
	fixture, gate := gatedFixture(t)
	ready := gate.Snapshot().LastUse
	bogus := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	if response := fixture.request(http.MethodGet, "/v1/members", "", bogus,
		map[string]string{activity.IntentHeader: activity.IntentPassive}); response.Code != http.StatusUnauthorized {
		t.Fatalf("passive invalid session: %d %s", response.Code, response.Body)
	}
	if !gate.Snapshot().LastUse.Equal(ready) {
		t.Fatal("a passive attempt counted as a use")
	}
	if response := fixture.request(http.MethodGet, "/v1/members", "", bogus,
		map[string]string{activity.IntentHeader: "bogus"}); response.Code != http.StatusBadRequest {
		t.Fatalf("bad header: %d", response.Code)
	}
	if !gate.Snapshot().LastUse.Equal(ready) {
		t.Fatal("a rejected header counted as a use")
	}
	if response := fixture.request(http.MethodGet, "/v1/members", "", bogus,
		map[string]string{activity.IntentHeader: activity.IntentUse}); response.Code != http.StatusUnauthorized {
		t.Fatalf("use invalid session: %d %s", response.Code, response.Body)
	}
	if !gate.Snapshot().LastUse.Equal(ready) {
		t.Fatal("an invalid credential counted as activity")
	}
}

func drainGate(t *testing.T, gate *activity.Gate) {
	t.Helper()
	time.Sleep(2 * time.Millisecond)
	closing, ok := gate.TryClose()
	if !ok || !closing.Decide(activity.HoldCounts{}, nil) {
		t.Fatal("gate did not drain")
	}
}

// Active finalizers count while open and remain admissible during drain.
func TestFinalizingRoutesCountWhileOpenAndFinishDuringDrain(t *testing.T) {
	for _, header := range []map[string]string{nil, {activity.IntentHeader: activity.IntentUse}} {
		f := newMailboxAPIFixture(t)
		gate := activity.New(activity.Config{IdleTimeout: time.Millisecond, Recheck: time.Millisecond})
		gate.SetReady()
		f.api.server.gate = gate
		sent := admitMailboxMessage(t, f, "finalize")
		before := gate.Snapshot().LastUse
		evidence := time.Now().UTC().Format(time.RFC3339Nano)
		status := `{"status":"busy","reason":null,"observed_at":"` + evidence + `","limit_hold":null,"native_support":{"start":true,"queue":true,"steer":true,"interrupt":true}}`
		for _, request := range []struct{ method, path, body string }{
			{http.MethodPost, "/v1/session:heartbeat", ""},
			{http.MethodPut, "/v1/session/agent-status", status},
		} {
			if response := f.api.request(request.method, request.path, request.body, f.agentHandle, header); response.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", request.method, request.path, response.Code, response.Body)
			}
		}
		if got := gate.Snapshot().LastUse; !got.After(before) {
			t.Fatalf("header=%v: an agent heartbeat did not count as activity", header)
		}
		drainGate(t, gate)
		f.api.repo.BeginDrain()
		// An ordinary use is still refused by the gate before its handler.
		started := f.api.request(http.MethodPost, "/v1/messages", messageBody(f, "after-drain"), f.operator,
			map[string]string{"Idempotency-Key": "after-drain", activity.IntentHeader: activity.IntentUse})
		if started.Code != http.StatusServiceUnavailable || errorCode(t, started) != "not_admitted_draining" {
			t.Fatalf("ordinary use during drain: %d %s", started.Code, started.Body)
		}
		ackPath := "/v1/members/" + f.agentMember + "/inbox:seen"
		ack := `{"ids":["` + sent.Message.ID + `"]}`
		malformed := f.api.request(http.MethodPost, ackPath, ack, f.agentHandle, map[string]string{activity.IntentHeader: "Use"})
		if malformed.Code != http.StatusBadRequest {
			t.Fatalf("malformed header on acknowledge: %d", malformed.Code)
		}
		// The acknowledgment commits during repository drain (M1 wire §10).
		acknowledged := f.api.request(http.MethodPost, ackPath, ack, f.agentHandle, header)
		if acknowledged.Code != http.StatusOK || !strings.Contains(acknowledged.Body.String(), `"state":"seen"`) {
			t.Fatalf("header=%v: acknowledge during drain: %d %s", header, acknowledged.Code, acknowledged.Body)
		}
		if state := queryString(t, f.api.store, "SELECT CASE WHEN seen_at_us IS NULL THEN 'unseen' ELSE 'seen' END FROM message_receipts WHERE message_id = ?", sent.Message.ID); state != "seen" {
			t.Fatalf("acknowledge did not commit: state=%s", state)
		}
		closed := f.api.request(http.MethodDelete, "/v1/session", "", f.agentHandle, header)
		if closed.Code == http.StatusServiceUnavailable && errorCode(t, closed) == "not_admitted_draining" {
			t.Fatalf("header=%v: the gate refused session close", header)
		}
	}
}

func TestCommandReportIsNeverRefusedByTheGate(t *testing.T) {
	for _, header := range []map[string]string{nil, {activity.IntentHeader: activity.IntentUse}} {
		fixture, gate := gatedFixture(t)
		serviceHandle := strings.Repeat("A", 43)
		fixture.server.serviceCommands = newFixtureServiceCommands(serviceHandle)
		drainGate(t, gate)
		report := fixture.request(http.MethodPost, "/v1/service-commands/"+fixtureCommandID+":report-result",
			`{"outcome":"succeeded","result":{"echoed":"hello"}}`, serviceHandle, header)
		if report.Code != http.StatusOK {
			t.Fatalf("header=%v: report during drain: %d %s", header, report.Code, report.Body)
		}
		claim := fixture.request(http.MethodPost, "/v1/service-commands:claim", "", serviceHandle,
			map[string]string{activity.IntentHeader: activity.IntentUse})
		if claim.Code != http.StatusOK {
			t.Fatalf("a passive service claim was refused by the gate: %d %s", claim.Code, claim.Body)
		}
	}
}

func queryString(t *testing.T, store *storage.Store, query string, args ...any) string {
	t.Helper()
	var value string
	if err := store.DB().QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestP6ActivityKeepsAnActiveRequestInflightButServicesStayPassive(t *testing.T) {
	f, gate := gatedFixture(t)
	operator, _ := bootstrapOperator(t, f, true)
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handler := f.server.intent(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { close(entered); <-release }))
	request := httptest.NewRequest(http.MethodGet, "/v1/members", nil)
	request.Header.Set("Authorization", session.AuthorizationScheme+" "+operator)
	go func() { defer close(done); handler.ServeHTTP(httptest.NewRecorder(), request) }()
	<-entered
	start := gate.Snapshot().LastUse
	time.Sleep(2 * time.Millisecond)
	if _, ok := gate.TryClose(); ok {
		t.Error("room closed while an active request was being served")
	}
	close(release)
	<-done
	if !gate.Snapshot().LastUse.After(start) {
		t.Fatal("request end did not count as activity")
	}
	for _, role := range []session.Role{session.RoleOperator, session.RoleAgent, session.RoleService} {
		issue := session.IssueRequest{Role: role}
		if role == session.RoleAgent {
			issue.ActingMemberID = "mem_00000000000000000000000000"
			issue.MemberEpoch = 1
		}
		if role == session.RoleService {
			issue.ActingServiceID = fixtureServiceID
		}
		issued, err := f.sessions.Issue(issue)
		if err != nil {
			t.Fatal(err)
		}
		for _, passive := range []bool{false, true} {
			before := gate.Snapshot().LastUse
			request := httptest.NewRequest(http.MethodPost, "/v1/session:heartbeat", nil)
			request.Header.Set("Authorization", session.AuthorizationScheme+" "+string(issued.Handle))
			if passive {
				request.Header.Set(activity.IntentHeader, activity.IntentPassive)
			}
			f.server.intent(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), request)
			moved := gate.Snapshot().LastUse.After(before)
			if moved != (role != session.RoleService && !passive) {
				t.Fatalf("role=%s passive=%v moved=%v", role, passive, moved)
			}
		}
	}
}
