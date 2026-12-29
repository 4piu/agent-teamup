package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

// The activity update is a live projection, never a durable report.
func TestWorkerviewActivityHTTP(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	host, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	report := `{"adapter":"claude-stream-json","app_process":null,"background_tasks":0,"state":"running","sub_state":"busy","reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null}`
	if res := f.request(http.MethodPut, "/v1/hosts/self/workers/"+created.MemberID, report, host, nil); res.Code != 204 {
		t.Fatalf("report: %d %s", res.Code, res.Body)
	}
	readWorker := func() json.RawMessage {
		t.Helper()
		res := f.request(http.MethodGet, "/v1/members/"+created.MemberID, "", operator, nil)
		if res.Code != http.StatusOK {
			t.Fatalf("member: %d %s", res.Code, res.Body)
		}
		var member struct {
			Worker json.RawMessage `json:"worker"`
		}
		decodeResponse(t, res, &member)
		assertContractSchema(t, "/components/schemas/Worker", member.Worker)
		return member.Worker
	}
	if worker := readWorker(); !strings.Contains(string(worker), `"activity":null`) {
		t.Fatalf("activity before update: %s", worker)
	}
	var before int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM durable_events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	path := "/v1/hosts/self/workers/" + created.MemberID + "/activity"
	if res := f.request(http.MethodPut, path, `{"text":"Running go test ./..."}`, host, nil); res.Code != 204 {
		t.Fatalf("activity: %d %s", res.Code, res.Body)
	}
	if worker := readWorker(); !strings.Contains(string(worker), `"activity":{"text":"Running go test ./...","since":`) {
		t.Fatalf("projection: %s", worker)
	}
	var after int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM durable_events`).Scan(&after); err != nil || after != before {
		t.Fatalf("activity changed durable events %d -> %d (%v)", before, after, err)
	}
	agent, _ := bootstrapTestAgent(t, f, "view-observer")
	for _, credential := range []string{agent, host} {
		for _, endpoint := range []string{"/v1/members", "/v1/members/" + created.MemberID, "/v1/snapshot"} {
			result := f.request(http.MethodGet, endpoint, "", credential, nil)
			if result.Code != 200 || strings.Contains(result.Body.String(), "Running go test") {
				t.Fatalf("non-person %s: %d %s", endpoint, result.Code, result.Body)
			}
		}
	}
	for _, body := range []string{`{}`, `{"text":""}`, `{"text":1}`, `{"text":"ok","extra":true}`} {
		if res := f.request(http.MethodPut, path, body, host, nil); res.Code != 400 {
			t.Fatalf("invalid %s: %d %s", body, res.Code, res.Body)
		}
	}
	if res := f.request(http.MethodPut, path, `{"text":null}`, host, nil); res.Code != 204 {
		t.Fatalf("clear: %d %s", res.Code, res.Body)
	}
}

// Access denial precedes member and cursor validation.
func TestWorkerviewConversationHTTPRefusals(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, f, true)
	agent, _ := bootstrapTestAgent(t, f, "workerview-agent")
	path := "/v1/workers/mem_00000000000000000000000000/conversation?before=a&after=b"
	res := f.request(http.MethodGet, path, "", agent, nil)
	if res.Code != 403 || !strings.Contains(res.Body.String(), "Only the room operator can read a worker's conversation.") {
		t.Fatalf("agent: %d %s", res.Code, res.Body)
	}
	res = f.request(http.MethodGet, path, "", operator, nil)
	if res.Code != 404 || !strings.Contains(res.Body.String(), "No such worker.") {
		t.Fatalf("missing: %d %s", res.Code, res.Body)
	}
}

func TestWorkerviewHTTPConversationRelay(t *testing.T) {
	f := newAPIFixture(t, nil)
	host, directory := installHTTPWorkerHost(t, f)
	operator, _ := bootstrapOperator(t, f, true)
	created := createHTTPWorker(t, f, operator, directory.info.ServiceID)
	path := "/v1/workers/" + created.MemberID + "/conversation"
	// Presence of both empty cursors is still invalid.
	for _, query := range []string{"?before=&after=", "?before=a&before=b", "?after=" + strings.Repeat("a", 257), "?unknown=x"} {
		if res := f.request(http.MethodGet, path+query, "", operator, nil); res.Code != 400 || !strings.Contains(res.Body.String(), `"code":"input_invalid"`) {
			t.Fatalf("query %s: %d %s", query, res.Code, res.Body)
		}
	}
	if res := f.request(http.MethodGet, path, "", host, nil); res.Code != 403 {
		t.Fatalf("host may read: %d %s", res.Code, res.Body)
	}
	var eventsBefore int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM durable_events`).Scan(&eventsBefore); err != nil {
		t.Fatal(err)
	}
	readResult := make(chan *httptest.ResponseRecorder, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() {
		req := httptest.NewRequest(http.MethodGet, path+"?before=c%3A100", nil).WithContext(ctx)
		req.Header.Set("Authorization", session.AuthorizationScheme+" "+operator)
		res := httptest.NewRecorder()
		f.handler.ServeHTTP(res, req)
		readResult <- res
	}()
	// The host poll may start first: the relay must wake it on admission.
	req := httptest.NewRequest(http.MethodGet, "/v1/hosts/self/conversation-reads", nil).WithContext(ctx)
	req.Header.Set("Authorization", session.AuthorizationScheme+" "+host)
	res := httptest.NewRecorder()
	f.handler.ServeHTTP(res, req)
	var polled struct {
		Reads []chat.ConversationRead `json:"reads"`
	}
	decodeResponse(t, res, &polled)
	if res.Code != 200 || len(polled.Reads) != 1 || polled.Reads[0].MemberID != created.MemberID || polled.Reads[0].Before != "c:100" {
		t.Fatalf("poll: %d %s", res.Code, res.Body)
	}
	answerPath := "/v1/hosts/self/conversation-reads/" + polled.Reads[0].ReadID
	for _, body := range []string{`{}`, `{"page":{}}`, `{"error":{"text":""}}`, `{"error":{"text":"x"},"page":{}}`, `{"error":{"text":"x","extra":true}}`} {
		if res := f.request(http.MethodPost, answerPath, body, host, nil); res.Code != 400 {
			t.Fatalf("invalid answer %s: %d %s", body, res.Code, res.Body)
		}
	}
	if res := f.request(http.MethodPost, answerPath, `{"error":{"text":"`+strings.Repeat("x", 256<<10)+`"}}`, host, nil); res.Code != 413 {
		t.Fatalf("oversize: %d %s", res.Code, res.Body)
	}
	body := `{"page":{"conversation":"c","items":[{"id":"p1","kind":"prompt","at":null,"text":"Asked text","text_bytes":10}],"older":null,"newer":"c:100","replaced":false}}`
	if res := f.request(http.MethodPost, answerPath, body, host, nil); res.Code != 204 {
		t.Fatalf("answer: %d %s", res.Code, res.Body)
	}
	select {
	case answer := <-readResult:
		if answer.Code != 200 || !strings.Contains(answer.Body.String(), `"text":"Asked text"`) || !strings.Contains(answer.Body.String(), `"older":null`) {
			t.Fatalf("read: %d %s", answer.Code, answer.Body)
		}
	case <-ctx.Done():
		t.Fatal("read never answered")
	}
	if res := f.request(http.MethodPost, answerPath, body, host, nil); res.Code != 404 {
		t.Fatalf("answered twice: %d %s", res.Code, res.Body)
	}
	var eventsAfter int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM durable_events`).Scan(&eventsAfter); err != nil || eventsAfter != eventsBefore {
		t.Fatalf("relay changed events %d -> %d: %v", eventsBefore, eventsAfter, err)
	}
}

func TestWorkerviewEmptyDirection(t *testing.T) {
	queries := []string{"", "?before=", "?after="}
	parsed := make([]chat.ConversationQuery, len(queries))
	for i, query := range queries {
		var err error
		parsed[i], err = parseConversationQuery(httptest.NewRequest("GET", "/conversation"+query, nil))
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range parsed {
		for j := i + 1; j < len(parsed); j++ {
			if reflect.DeepEqual(parsed[i], parsed[j]) {
				t.Fatalf("directions %q and %q joined", queries[i], queries[j])
			}
		}
	}
}

func TestWorkerviewAnswerErrorSchema(t *testing.T) {
	for _, body := range []string{`{"error":{"code":"input_invalid","text":"cursor is invalid"}}`, `{"error":{"code":"conversation_unreadable","text":"History isn't readable."}}`} {
		var answer chat.ConversationAnswer
		request := httptest.NewRequest("POST", "/", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if err := decodeWorkerviewBody(request, &answer, "answer", 256<<10); err != nil {
			t.Fatal(err)
		}
	}
	for _, body := range []string{`{"error":{"text":"no code"}}`, `{"error":{"code":"unknown","text":"bad code"}}`} {
		var answer chat.ConversationAnswer
		request := httptest.NewRequest("POST", "/", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if err := decodeWorkerviewBody(request, &answer, "answer", 256<<10); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}

func TestConversationAnswerKeepsNativeRefusalText(t *testing.T) {
	refusal := strings.Repeat("line\n", 600)
	body, err := json.Marshal(chat.ConversationAnswer{Error: &chat.ConversationReadError{Code: "worker_refused", Text: refusal}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	var answer chat.ConversationAnswer
	if err := decodeConversationAnswer(req, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Error == nil || answer.Error.Text != refusal {
		t.Fatal("the native refusal text changed")
	}
}
