package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Well-formed IDs: the CLI checks an ID's shape before any request.
const (
	testMessageID      = "msg_k9pztcj956za2r5krxyrda3skw"
	testOtherMessageID = "msg_24sxhqyd6pgcjpqsk92cyhanym"
	testNoticeID       = "ntc_tk55hfyvjfamz6ns6ch13k0ayr"
)

func TestInboxOptionsAreForwardOnly(t *testing.T) {
	for _, arguments := range [][]string{
		{"inbox"},
		{"inbox", "--after", "7", "--channel", "chn_x", "--limit", "1", "--json"},
		{"inbox", "--limit", "100"},
		{"inbox", "--summary"},
		{"inbox", "--summary", "--json"},
	} {
		if _, err := parseChat(arguments); err != nil {
			t.Errorf("valid inbox arguments rejected %v: %v", arguments, err)
		}
	}
	for _, arguments := range [][]string{
		{"inbox", "--at-or-before", "7"},
		{"inbox", "--after", "-1"},
		{"inbox", "--after", "x"},
		{"inbox", "--limit", "0"},
		{"inbox", "--limit", "101"},
		{"inbox", "--sender", "mem_x"},
		{"inbox", testMessageID},
		{"inbox", "--summary", "--after", "7"},
		{"inbox", "--summary", "--channel", "chn_x"},
	} {
		if _, err := parseChat(arguments); err == nil {
			t.Errorf("invalid inbox arguments accepted: %v", arguments)
		}
	}
}

func TestAcknowledgeValidatesIDsBeforeAnyRequest(t *testing.T) {
	hundred := make([]string, 0, 101)
	for index := 0; index < 101; index++ {
		hundred = append(hundred, testMessageID)
	}
	if _, err := parseChat(append([]string{"acknowledge"}, hundred[:100]...)); err != nil {
		t.Fatalf("100 IDs rejected: %v", err)
	}
	if _, err := parseChat([]string{"acknowledge", testMessageID, testNoticeID, "--json"}); err != nil {
		t.Fatalf("a message and a notice rejected: %v", err)
	}
	for _, arguments := range [][]string{{"show", "msg_x"}, {"show", "del_x"}, {"show"}, {"show", testMessageID, testNoticeID}} {
		if _, err := parseChat(arguments); err == nil {
			t.Errorf("invalid show accepted: %v", arguments)
		}
	}
	for _, arguments := range [][]string{
		{"acknowledge"},
		append([]string{"acknowledge"}, hundred...),
		{"acknowledge", "del_x"},
		{"acknowledge", "msg_"},
		{"acknowledge", "msg_x"},
		{"acknowledge", testMessageID + "0"},
		{"acknowledge", "mem_tk55hfyvjfamz6ns6ch13k0ayr"},
		{"acknowledge", testMessageID, "17"},
		{"acknowledge", "--through", "17"},
		{"acknowledge", testMessageID, "--sequence", "17"},
	} {
		// RunWithIO parses before it looks for a project or server, so a
		// usage exit proves no request was made.
		var stdout, stderr bytes.Buffer
		code := RunWithIO(append([]string{"chat"}, append(arguments, "--json")...), nil, strings.NewReader(""), &stdout, &stderr)
		if code != ExitUsage || stdout.Len() != 0 || !json.Valid(stderr.Bytes()) {
			t.Errorf("acknowledge %v: exit=%d stdout=%q stderr=%q", arguments[1:], code, stdout.String(), stderr.String())
		}
	}
}

func TestRemovedChatCommandsAreUnknown(t *testing.T) {
	for _, arguments := range [][]string{
		{"deliveries"},
		{"delivery", "del_x"},
		{"redeliver", testMessageID, "--recipient", "mem_x", "--predecessor", "del_x"},
		{"clear-queue", "--recipient", "mem_x", "--yes"},
	} {
		var stdout, stderr bytes.Buffer
		code := RunWithIO(append([]string{"chat"}, arguments...), nil, strings.NewReader(""), &stdout, &stderr)
		want := fmt.Sprintf("unknown chat command %q", arguments[0])
		if code != ExitUsage || stdout.Len() != 0 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%s: exit=%d stdout=%q stderr=%q", arguments[0], code, stdout.String(), stderr.String())
		}
		if _, ok := chatHelp[arguments[0]]; ok {
			t.Errorf("%s still has help", arguments[0])
		}
		for _, listed := range commandOrder("chat") {
			if listed == arguments[0] {
				t.Errorf("%s is still listed", arguments[0])
			}
		}
	}
}

func TestMailboxClientPaths(t *testing.T) {
	var paths []string
	client := &chatAPIClient{http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		paths = append(paths, request.URL.RequestURI())
		return chatTestResponse(`{}`), nil
	})}}
	session := chatSession{Handle: "private", MemberID: "mem_h"}
	page, _ := parseChat([]string{"inbox", "--after", "7", "--channel", "chn_x", "--limit", "5"})
	result, err := client.inbox(context.Background(), page, session)
	if err != nil || result["channel_filter"] != "chn_x" {
		t.Fatalf("inbox result=%#v err=%v", result, err)
	}
	asJSON, _ := parseChat([]string{"inbox", "--channel", "chn_x", "--json"})
	if result, err := client.inbox(context.Background(), asJSON, session); err != nil || len(result) != 0 {
		t.Fatalf("JSON inbox is not the server page: %#v err=%v", result, err)
	}
	paths = paths[:1]
	plain, _ := parseChat([]string{"inbox"})
	summary, _ := parseChat([]string{"inbox", "--summary"})
	for _, call := range []func() (map[string]any, error){
		func() (map[string]any, error) { return client.inbox(context.Background(), plain, session) },
		func() (map[string]any, error) { return client.inbox(context.Background(), summary, session) },
		func() (map[string]any, error) { return client.show(context.Background(), testMessageID, session) },
		func() (map[string]any, error) { return client.show(context.Background(), testNoticeID, session) },
	} {
		if _, err := call(); err != nil {
			t.Fatal(err)
		}
	}
	parsed, err := url.Parse(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if parsed.Path != "/v1/members/mem_h/inbox" || query.Get("after_sequence") != "7" || query.Get("channel_id") != "chn_x" ||
		query.Get("limit") != "5" || len(query) != 3 {
		t.Fatalf("inbox URL=%s", paths[0])
	}
	want := []string{"/v1/members/mem_h/inbox", "/v1/members/mem_h/inbox/summary", "/v1/messages/" + testMessageID, "/v1/members/mem_h/notices/" + testNoticeID}
	if strings.Join(paths[1:], " ") != strings.Join(want, " ") {
		t.Fatalf("paths=%v", paths)
	}
	// Without a human member there is no mailbox, and no request is made.
	paths = nil
	if _, err := client.inbox(context.Background(), plain, chatSession{Handle: "private"}); err == nil || len(paths) != 0 {
		t.Fatalf("memberless inbox err=%v paths=%v", err, paths)
	}
	if !attachedChat(chatOptions{command: "show", args: []string{testNoticeID}}) || attachedChat(chatOptions{command: "show", args: []string{testMessageID}}) {
		t.Fatal("only a notice read acts as the human member")
	}
}

func TestAcknowledgeRequestShapeAndLostResponseRetry(t *testing.T) {
	var bodies [][]byte
	client := &chatAPIClient{intent: chatIntentUse, http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodPost || request.URL.Path != "/v1/members/mem_h/inbox:acknowledge" ||
			request.Header.Get(chatIntentHeader) != chatIntentPassive {
			t.Errorf("request=%s %s intent=%v", request.Method, request.URL.Path, request.Header.Values(chatIntentHeader))
		}
		body, _ := io.ReadAll(request.Body)
		bodies = append(bodies, body)
		if len(bodies) == 1 {
			return nil, errors.New("lost acknowledgment response")
		}
		return chatTestResponse(`{"items":[{"id":"msg_x","state":"acknowledged","acknowledged_at":"2026-10-11T00:00:00Z"},{"id":"ntc_y","state":"closed","closed_reason":"channel_deleted"},{"id":"msg_z","state":"not_found"}]}`), nil
	})}}
	result, err := client.acknowledge(context.Background(), []string{"msg_x", "ntc_y", "msg_z"}, chatSession{Handle: "private", MemberID: "mem_h"})
	if err != nil || len(bodies) != 2 || !bytes.Equal(bodies[0], bodies[1]) || string(bodies[1]) != `{"ids":["msg_x","ntc_y","msg_z"]}` {
		t.Fatalf("result=%#v err=%v bodies=%q", result, err, bodies)
	}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "acknowledge", result, false); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"msg_x: acknowledged at 2026-10-11T00:00:00Z", "ntc_y: closed (channel_deleted); not acknowledged", "msg_z: not found"} {
		if !strings.Contains(human.String(), expected) {
			t.Errorf("acknowledge output omitted %q: %s", expected, human.String())
		}
	}
}

func TestSendOutputReportsAdmissionWithoutReceipts(t *testing.T) {
	send := map[string]any{"idempotency_key": "key", "idempotency_replayed": false, "message": map[string]any{
		"id": "msg_x", "accepted_sequence": json.Number("7"),
		"read_state": []any{map[string]any{"member_id": "mem_x", "state": "unread"}, map[string]any{"member_id": "mem_h", "state": "unread"}},
	}}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "send", send, false); err != nil {
		t.Fatal(err)
	}
	text := human.String()
	for _, expected := range []string{"Sent msg_x at sequence 7 (idempotency key key)", "  mem_x: unread\n", "  mem_h: unread\n"} {
		if !strings.Contains(text, expected) {
			t.Errorf("send output omitted %q: %s", expected, text)
		}
	}
	for _, forbidden := range []string{"deliver", "queue", "receipt", "disposition", "replayed", "<nil>"} {
		if strings.Contains(strings.ToLower(text), forbidden) {
			t.Errorf("send output mentions %q: %s", forbidden, text)
		}
	}
	human.Reset()
	send["idempotency_replayed"] = true
	if err := writeChatOutput(&human, "send", send, false); err != nil || !strings.Contains(human.String(), "replayed") {
		t.Fatalf("replayed send output=%q err=%v", human.String(), err)
	}
}

func TestInboxAndShowHumanOutput(t *testing.T) {
	page := map[string]any{
		"messages": []any{
			map[string]any{"id": "msg_a", "accepted_sequence": json.Number("3"), "created_at": "T3", "sender_member_id": "mem_a", "channel_id": "chn_x", "priority": "normal", "content": map[string]any{"text": "first"}},
			map[string]any{"id": "msg_c", "accepted_sequence": json.Number("9"), "created_at": "T9", "sender_member_id": "mem_b", "channel_id": "chn_x", "priority": "priority", "content": map[string]any{"text": "third"}},
		},
		"notices": []any{map[string]any{"id": "ntc_b", "sequence": json.Number("5"), "kind": "delivery_closed", "created_at": "T5", "state": "unread",
			"body": map[string]any{"message_id": "msg_old", "channel_name": "design", "recipient_member_id": "mem_c", "recipient_label": "Codex", "closed_reason": "recipient_dismissed", "excerpt": "old text"}}},
		"has_more": true, "next_after_sequence": json.Number("9"), "unread_total": json.Number("5"), "unread_priority": json.Number("1"), "unread_notices": json.Number("1"),
		"channel_filter": "chn_x",
	}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "inbox", page, false); err != nil {
		t.Fatal(err)
	}
	text := human.String()
	first, notice, third := strings.Index(text, "msg_a T3 from mem_a in chn_x (normal): first"), strings.Index(text, "ntc_b"), strings.Index(text, "msg_c T9 from mem_b in chn_x (priority): third")
	if first < 0 || notice < first || third < notice {
		t.Fatalf("inbox is not one ascending list: %s", text)
	}
	for _, expected := range []string{"Codex (mem_c) in #design closed: recipient_dismissed; excerpt: old text", "Unread: 5 (1 priority, 1 notices)", "teamup chat inbox --after 9 --channel chn_x"} {
		if !strings.Contains(text, expected) {
			t.Errorf("inbox output omitted %q: %s", expected, text)
		}
	}
	human.Reset()
	delete(page, "has_more")
	if err := writeChatOutput(&human, "inbox", page, false); err != nil || strings.Contains(human.String(), "--after") {
		t.Fatalf("last page offered a continuation: %s", human.String())
	}

	human.Reset()
	summary := map[string]any{"unread_total": json.Number("2"), "unread_priority": json.Number("0"), "unread_notices": json.Number("1"),
		"senders": []any{map[string]any{"member_id": "mem_a", "label": "Owner"}}, "priority_ids": []any{}, "more": false}
	if err := writeChatOutput(&human, "inbox", summary, false); err != nil || !strings.Contains(human.String(), "Unread: 2 (0 priority, 1 notices)") || !strings.Contains(human.String(), "from Owner (mem_a)") {
		t.Fatalf("summary output=%q err=%v", human.String(), err)
	}

	human.Reset()
	message := map[string]any{"id": "msg_x", "accepted_sequence": json.Number("4"), "sender_member_id": "mem_a", "recipient_member_ids": []any{"mem_b", "mem_c", "mem_d"}, "content": map[string]any{"text": "hi"},
		"read_state": []any{
			map[string]any{"member_id": "mem_b", "state": "unread"},
			map[string]any{"member_id": "mem_c", "state": "acknowledged", "acknowledged_at": "T7"},
			map[string]any{"member_id": "mem_d", "state": "closed", "closed_reason": "channel_deleted"},
		}}
	if err := writeChatOutput(&human, "show", message, false); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"msg_x", "mem_b: unread", "mem_c: acknowledged at T7", "mem_d: closed (channel_deleted)"} {
		if !strings.Contains(human.String(), expected) {
			t.Errorf("show omitted %q: %s", expected, human.String())
		}
	}
	// A message from before read tracking has no read state and shows none.
	human.Reset()
	message["read_state"] = nil
	if err := writeChatOutput(&human, "show", message, false); err != nil || strings.Count(human.String(), "\n") != 1 {
		t.Fatalf("untracked show=%q err=%v", human.String(), err)
	}
	human.Reset()
	if err := writeChatOutput(&human, "show", page["notices"].([]any)[0], false); err != nil || !strings.Contains(human.String(), "notice delivery_closed (unread)") {
		t.Fatalf("notice show=%q err=%v", human.String(), err)
	}
}

func TestWatchOmitsOnlyWakeFrames(t *testing.T) {
	stream := "event: mailbox.wake\ndata: {\"type\":\"mailbox.wake\",\"session_id\":\"ses_x\",\"unread_total\":1}\n\n" +
		"id: 8\nevent: durable.event\ndata: {\"type\":\"message.read_state.updated\",\"resource\":{\"type\":\"message\",\"id\":\"msg_x\"}}\n\n"
	events := make(chan sseEvent, 2)
	if err := readSSE(context.Background(), strings.NewReader(stream), events); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	wake, durable := <-events, <-events
	if watchShowsEvent(wake) || !watchShowsEvent(durable) {
		t.Fatalf("wake shown=%t durable shown=%t", watchShowsEvent(wake), watchShowsEvent(durable))
	}
	var output bytes.Buffer
	if err := writeWatchEvent(&output, durable, false); err != nil || !strings.HasPrefix(output.String(), "8 durable.event ") {
		t.Fatalf("durable line=%q err=%v", output.String(), err)
	}
}
