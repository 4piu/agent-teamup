package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// questionTransport answers the Q&A routes and records send bodies; other
// requests go to the instruction fixture.
type questionTransport struct {
	instructionTransport
	mu    sync.Mutex
	sends []string
	paths []string
}

func (transport *questionTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.mu.Lock()
	transport.paths = append(transport.paths, request.Method+" "+request.URL.Path)
	if request.Method == http.MethodPost && request.URL.Path == "/v1/messages" && request.Body != nil {
		data, _ := io.ReadAll(request.Body)
		transport.sends = append(transport.sends, string(data))
		request.Body = io.NopCloser(strings.NewReader(string(data)))
	}
	transport.mu.Unlock()
	var body string
	switch {
	case strings.HasSuffix(request.URL.Path, "/question-batch:submit"):
		body = `{"message_id":"msg_00000000000000000000000000","state":"answered","sequence":9,"reply_status":"sent","reply_message_id":"msg_00000000000000000000000001"}`
	case strings.HasSuffix(request.URL.Path, "/question-batch:withdraw"):
		body = `{"message_id":"msg_00000000000000000000000000","state":"withdrawn","sequence":9}`
	case strings.HasSuffix(request.URL.Path, "/question-batches"):
		body = `{"items":[],"next_after_sequence":0,"has_more":false,"total":0}`
	default:
		return transport.instructionTransport.RoundTrip(request)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

// The Copilot bridge decodes strictly: it accepts send's question_batch and
// the Q&A methods, refuses an unknown batch field, and sends a plain send as
// before.
func TestCopilotBridgeForwardsQuestionBatchSendAndTools(t *testing.T) {
	transport := &questionTransport{}
	room := newTransportRoom(t, transport, sharedRoomOptions{})
	ctx := context.Background()
	plain := `{"idempotency_key":"plain","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_human"],"text":"hello"}`
	asking := `{"idempotency_key":"asking","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_human"],"text":"hello",` +
		`"question_batch":{"answerer_member_id":"mem_human","questions":[{"id":"q1","prompt":"Which?","choices":[{"id":"a","label":"A"}]}]}}`
	for _, payload := range []string{plain, asking} {
		if _, err := dispatchBridgeOperation(ctx, room, "chat.send", json.RawMessage(payload)); err != nil {
			t.Fatalf("send %s: %v", payload, err)
		}
	}
	unknown := strings.Replace(asking, `"prompt":"Which?"`, `"prompt":"Which?","due":"now"`, 1)
	if _, err := dispatchBridgeOperation(ctx, room, "chat.send", json.RawMessage(unknown)); err == nil {
		t.Fatal("an unknown batch field was accepted")
	}
	for method, payload := range map[string]string{
		"chat." + connectorchat.ToolQuestionBatchSubmit:   `{"message_id":"msg_00000000000000000000000000","answers":[{"question_id":"q1","choice_ids":["a"]}],"idempotency_key":"a"}`,
		"chat." + connectorchat.ToolQuestionBatchWithdraw: `{"message_id":"msg_00000000000000000000000000","idempotency_key":"w"}`,
		"chat." + connectorchat.ToolQuestionBatches:       `{}`,
	} {
		if _, err := dispatchBridgeOperation(ctx, room, method, json.RawMessage(payload)); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.sends) != 2 || strings.Contains(transport.sends[0], "question_batch") || !strings.Contains(transport.sends[1], `"question_batch":`) {
		t.Fatalf("send bodies = %q", transport.sends)
	}
	joined := strings.Join(transport.paths, "\n")
	for _, want := range []string{"/question-batch:submit", "/question-batch:withdraw", "/question-batches"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s in\n%s", want, joined)
		}
	}
}

// The bridge owner admits the Q&A methods and validates them before any
// attachment.
func TestCopilotBridgeOwnerAdmitsQuestionBatchMethods(t *testing.T) {
	o := ownerFixture(t)
	for _, method := range []string{connectorchat.ToolQuestionBatchSubmit, connectorchat.ToolQuestionBatchWithdraw, connectorchat.ToolQuestionBatches} {
		_, err := o.dispatch(context.Background(), "chat."+method, json.RawMessage(`{"message_id":"nope","state":"closed"}`))
		if err == nil || errors.Is(err, connectorchat.ErrUnsupportedToolMethod) {
			t.Fatalf("%s = %v", method, err)
		}
	}
}
