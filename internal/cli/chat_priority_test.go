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

func TestSendUsesRequestBoundAndOriginalReplayBody(t *testing.T) {
	options, err := parseChat([]string{"send", "--channel", "chn_x", "--to", "mem_x", "--to", "mem_h", "--text", "Hello", "--priority", "urgent", "--idempotency-key", "original-key"})
	if err != nil {
		t.Fatal(err)
	}
	var requests int
	var original []byte
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/v1/snapshot" {
			t.Error("send read the snapshot for a removed send budget")
		}
		requests++
		deadline, ok := request.Context().Deadline()
		if !ok || time.Until(deadline) < chatRequestTimeout-time.Second || time.Until(deadline) > chatRequestTimeout {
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
		if len(message) != 4 || message["priority"] != "urgent" {
			t.Errorf("request=%s", body)
		}
		return chatTestResponse(`{"message":{"id":"msg_x","read_state":[{"member_id":"mem_x","state":"unread"},{"member_id":"mem_h","state":"unread"}]},"idempotency_replayed":true}`), nil
	})}}
	result, err := client.send(context.Background(), options, chatSession{Handle: "private"}, strings.NewReader(""))
	if err != nil || requests != 2 || result["idempotency_key"] != "original-key" {
		t.Fatalf("result=%#v calls=%d err=%v", result, requests, err)
	}
}

func TestLostSendResponsePreservesGeneratedKeyForHumanRecovery(t *testing.T) {
	var key string
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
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
			return chatTestResponse(`{"members":[{"id":"mem_old","kind":"agent","membership":"dismissed","presence":"offline","activity":null,"display_name":"gone"},{"id":"mem_busy","kind":"agent","membership":"active","presence":"online","activity":{"status":"busy","reason":{"summary":"Waiting for quota"},"observed_at":null,"historical":false},"delivery_paused":true,"display_name":"Worker"},{"id":"mem_h","kind":"human","membership":"active","presence":"offline","activity":null,"delivery_paused":false,"display_name":"Owner"}]}`), nil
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
	if one(options, "channel") != "chn_global" || strings.Join(options.values["to"], ",") != "mem_busy,mem_h" || one(options, "priority") != "urgent" || one(options, "text") != "first line\nsecond line\n" {
		t.Fatalf("selected=%#v", options)
	}
	if !strings.Contains(output.String(), "presence=online; activity=busy; paused=true; Waiting for quota") || strings.Contains(output.String(), "gone") || strings.Contains(output.String(), "chn_old") {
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

func TestGuidedChatPriorityErrorListsEveryChoice(t *testing.T) {
	client := &chatAPIClient{}
	options, _ := parseChat([]string{"send", "--channel", "chn_x", "--to", "mem_x", "--text", "ready"})
	err := client.prepareChat(context.Background(), &options, chatSession{}, strings.NewReader("4\n"), io.Discard, true)
	if err == nil || err.Error() != "choose priority 1, 2 or 3" {
		t.Fatalf("priority error = %v", err)
	}
}

func TestCanonicalRosterHumanOutput(t *testing.T) {
	var output bytes.Buffer
	member := map[string]any{"id": "mem_x", "kind": "agent", "membership": "active", "display_name": "Worker", "presence": "online", "delivery_paused": true, "control_mode": "managed", "activity": map[string]any{"status": "busy", "historical": false, "reason": map[string]any{"code": "quota", "summary": "Usage limit"}}}
	if err := writeChatOutput(&output, "members", map[string]any{"members": []any{member}}, false); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"NAME", "PRESENCE", "ACTIVITY", "active+paused", "online", "busy", "agent/managed"} {
		if !strings.Contains(output.String(), expected) {
			t.Errorf("roster omitted %s: %s", expected, output.String())
		}
	}
	output.Reset()
	member["presence"] = "offline"
	member["last_online_at"] = "2026-10-11T12:05:00Z"
	activity := member["activity"].(map[string]any)
	activity["historical"] = true
	activity["observed_at"] = "2026-10-11T12:00:00Z"
	if err := writeChatOutput(&output, "members", map[string]any{"members": []any{member}}, false); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"offline", "last busy; seen ", "2026-10-11 12:05Z"} {
		if !strings.Contains(output.String(), expected) {
			t.Errorf("historical roster omitted %s: %s", expected, output.String())
		}
	}
	output.Reset()
	humanMember := map[string]any{"id": "mem_h", "kind": "human", "membership": "active", "display_name": "Owner", "presence": "offline", "activity": nil, "delivery_paused": false, "control_mode": nil}
	if err := writeChatOutput(&output, "members", map[string]any{"members": []any{humanMember}}, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "control=") || strings.Contains(output.String(), "<nil>") {
		t.Errorf("human roster row shows agent-only control: %s", output.String())
	}
}
