package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type chatTestTransport func(*http.Request) (*http.Response, error)

func (transport chatTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}
func chatTestResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestSendUsesEffectiveRoomBudgetAndOriginalReplayBody(t *testing.T) {
	options, err := parseChat([]string{"send", "--channel", "chn_x", "--to", "mem_x", "--to", "mem_h", "--text", "Hello", "--priority", "priority", "--idempotency-key", "original-key"})
	if err != nil {
		t.Fatal(err)
	}
	var requests int
	var original []byte
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/v1/snapshot" {
			return chatTestResponse(`{"send_wait_timeout_ms":45000}`), nil
		}
		requests++
		deadline, ok := request.Context().Deadline()
		if !ok || time.Until(deadline) < 54*time.Second || time.Until(deadline) > 55*time.Second {
			t.Errorf("send deadline=%s", time.Until(deadline))
		}
		if request.Header.Get("Idempotency-Key") != "original-key" {
			t.Errorf("lost original key")
		}
		body, _ := io.ReadAll(request.Body)
		if requests == 1 {
			original = body
			return nil, errors.New("lost response")
		}
		if !bytes.Equal(body, original) {
			t.Errorf("replay changed body: %s versus %s", body, original)
		}
		var message map[string]any
		if err := json.Unmarshal(body, &message); err != nil {
			t.Fatal(err)
		}
		if len(message) != 4 || message["priority"] != "priority" {
			t.Errorf("request=%s", body)
		}
		return chatTestResponse(`{"message":{"id":"msg_x"},"recipient_results":[{"recipient_member_id":"mem_x","disposition":"queued","queue_location":"teamup","recipient":{"status":"offline","delivery_paused":false}}],"idempotency_replayed":true}`), nil
	})}}
	result, err := client.send(context.Background(), options, chatSession{Handle: "private"}, strings.NewReader(""))
	if err != nil || requests != 2 || result["idempotency_key"] != "original-key" {
		t.Fatalf("result=%#v calls=%d err=%v", result, requests, err)
	}
}

func TestSendRejectsMissingInvalidOrOverflowingBudgetBeforeAdmission(t *testing.T) {
	for _, snapshot := range []string{`{}`, `{"send_wait_timeout_ms":0}`, `{"send_wait_timeout_ms":-1}`, `{"send_wait_timeout_ms":1.5}`, `{"send_wait_timeout_ms":9223372036854775807}`} {
		client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
			if request.Method != http.MethodGet {
				t.Error("invalid budget admitted a message")
			}
			return chatTestResponse(snapshot), nil
		})}}
		options, _ := parseChat([]string{"send", "--channel", "chn_x", "--to", "mem_x", "--text", "hello"})
		if _, err := client.send(context.Background(), options, chatSession{Handle: "private"}, strings.NewReader("")); err == nil {
			t.Errorf("accepted budget %s", snapshot)
		}
	}
}

func TestLostSendResponsePreservesGeneratedKeyForHumanRecovery(t *testing.T) {
	var key string
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/v1/snapshot" {
			return chatTestResponse(`{"send_wait_timeout_ms":20000}`), nil
		}
		if key != "" && key != request.Header.Get("Idempotency-Key") {
			t.Error("retry changed generated key")
		}
		key = request.Header.Get("Idempotency-Key")
		return nil, errors.New("lost send response")
	})}}
	options, _ := parseChat([]string{"send", "--channel", "chn_x", "--to", "mem_x", "--text", "hello"})
	_, err := client.send(context.Background(), options, chatSession{Handle: "private"}, strings.NewReader(""))
	var failure *cliAPIError
	if !errors.As(err, &failure) || failure.Code != "outcome_unknown" || key == "" || !strings.Contains(failure.Message, "--idempotency-key "+key) || !strings.Contains(failure.Message, "identical request") {
		t.Fatalf("uncertain send lost recovery key: key=%q err=%v", key, err)
	}
}

func TestGuidedChatSelectsCanonicalMembersAndOnlyMissingFields(t *testing.T) {
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		switch request.URL.Path {
		case "/v1/channels":
			return chatTestResponse(`{"channels":[{"id":"chn_global","name":"global","status":"active"},{"id":"chn_old","name":"old","status":"archived"}]}`), nil
		case "/v1/members":
			return chatTestResponse(`{"members":[{"id":"mem_old","kind":"agent","membership":"dismissed","status":"offline","display_name":"gone"},{"id":"mem_busy","kind":"agent","membership":"active","status":"busy","delivery_paused":true,"display_name":"Worker","reason":{"summary":"Waiting for quota"}},{"id":"mem_h","kind":"human","membership":"active","status":"offline","delivery_paused":false,"display_name":"Owner"}]}`), nil
		default:
			t.Fatalf("unexpected request %s", request.URL.Path)
			return nil, nil
		}
	})}}
	options, _ := parseChat([]string{"send"})
	var output bytes.Buffer
	err := client.prepareChat(context.Background(), &options, chatSession{Handle: "private"}, strings.NewReader("1\n1,2\n2\nfirst line\nsecond line\n.\n"), &output, true)
	if err != nil {
		t.Fatal(err)
	}
	if one(options, "channel") != "chn_global" || strings.Join(options.values["to"], ",") != "mem_busy,mem_h" || one(options, "priority") != "priority" || one(options, "text") != "first line\nsecond line\n" {
		t.Fatalf("selected=%#v", options)
	}
	if !strings.Contains(output.String(), "status=busy; paused=true; Waiting for quota") || strings.Contains(output.String(), "gone") || strings.Contains(output.String(), "chn_old") {
		t.Fatalf("choices=%s", output.String())
	}
	complete, _ := parseChat([]string{"send", "--channel", "chn_fixed", "--to", "mem_fixed", "--text", "fixed", "--priority", "normal"})
	output.Reset()
	if err := client.prepareChat(context.Background(), &complete, chatSession{}, strings.NewReader(""), &output, true); err != nil || output.Len() != 0 {
		t.Fatalf("supplied flags prompted: %s; %v", output.String(), err)
	}
}

func TestGuidedChatRetainsTextAfterBufferedChoices(t *testing.T) {
	client := &chatAPIClient{}
	options, _ := parseChat([]string{"send", "--channel", "chn_x", "--to", "mem_x", "--text-file", "-"})
	if err := client.prepareChat(context.Background(), &options, chatSession{}, strings.NewReader("2\nmessage remaining in buffered stdin\n"), io.Discard, true); err != nil {
		t.Fatal(err)
	}
	if one(options, "text") != "message remaining in buffered stdin\n" || one(options, "text-file") != "" {
		t.Fatalf("lost buffered text: %#v", options)
	}
}

func TestClearQueueConfirmationReplayAndExcludedExecutingOutput(t *testing.T) {
	options, _ := parseChat([]string{"clear-queue", "--recipient", "mem_x", "--idempotency-key", "clear-original"})
	calls := 0
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		calls++
		if request.Method != http.MethodPost || request.URL.Path != "/v1/members/mem_x/queue:clear" || request.Header.Get("Idempotency-Key") != "clear-original" {
			t.Errorf("request=%s %s key=%s", request.Method, request.URL.Path, request.Header.Get("Idempotency-Key"))
		}
		if calls == 1 {
			return nil, errors.New("lost clear response")
		}
		return chatTestResponse(`{"member_id":"mem_x","cancelled_count":2,"cancelled_delivery_ids":["del_1","del_2"],"excluded_executing_count":1,"idempotency_replayed":true}`), nil
	})}}
	if _, err := client.clearQueue(context.Background(), options, chatSession{Handle: "private"}, strings.NewReader("no\n"), io.Discard); err == nil || calls != 0 {
		t.Fatalf("declined clear reached API: calls=%d err=%v", calls, err)
	}
	result, err := client.clearQueue(context.Background(), options, chatSession{Handle: "private"}, strings.NewReader("yes\n"), io.Discard)
	if err != nil || calls != 2 {
		t.Fatalf("clear calls=%d err=%v", calls, err)
	}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "clear-queue", result, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(human.String(), "Cleared 2 pending deliveries") || !strings.Contains(human.String(), "excluded 1 executing") || !strings.Contains(human.String(), "History and native-accepted input are preserved") {
		t.Fatalf("clear output=%s", human.String())
	}
}

func TestCanonicalRosterAndPriorityReceiptHumanOutput(t *testing.T) {
	var output bytes.Buffer
	member := map[string]any{"id": "mem_x", "kind": "agent", "membership": "active", "display_name": "Worker", "status": "busy", "delivery_paused": true, "control_mode": "managed", "reason": map[string]any{"code": "quota", "summary": "Usage limit"}}
	if err := writeChatOutput(&output, "members", map[string]any{"members": []any{member}}, false); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"membership=active", "status=busy", "paused=true", "control=managed", "quota: Usage limit"} {
		if !strings.Contains(output.String(), expected) {
			t.Errorf("roster omitted %s: %s", expected, output.String())
		}
	}
	output.Reset()
	humanMember := map[string]any{"id": "mem_h", "kind": "human", "membership": "active", "display_name": "Owner", "status": "offline", "delivery_paused": false, "control_mode": nil}
	if err := writeChatOutput(&output, "members", map[string]any{"members": []any{humanMember}}, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "control=") || strings.Contains(output.String(), "<nil>") {
		t.Errorf("human roster row shows agent-only control: %s", output.String())
	}
	output.Reset()
	if err := writeHumanRecipientResults(&output, []any{map[string]any{"recipient_member_id": "mem_x", "disposition": "queued", "queue_location": "teamup", "recipient": member, "priority_result": map[string]any{"action": "interrupt", "outcome": "applied"}, "reason": map[string]any{"code": "input_rejected", "summary": "Task cancelled; message retained"}}}); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"mem_x: queued", "status=busy; paused=true; queue=teamup", "priority=interrupt/applied", "input_rejected: Task cancelled; message retained"} {
		if !strings.Contains(output.String(), expected) {
			t.Errorf("receipt omitted %s: %s", expected, output.String())
		}
	}
}
