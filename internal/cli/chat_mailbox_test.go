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
	if _, err := parseChat(append([]string{"seen"}, hundred[:100]...)); err != nil {
		t.Fatalf("100 IDs rejected: %v", err)
	}
	if _, err := parseChat([]string{"seen", testMessageID, testOtherMessageID, "--json"}); err != nil {
		t.Fatalf("a message and a notice rejected: %v", err)
	}
	for _, arguments := range [][]string{{"show", "msg_x"}, {"show", "del_x"}, {"show"}, {"show", testMessageID, testNoticeID}} {
		if _, err := parseChat(arguments); err == nil {
			t.Errorf("invalid show accepted: %v", arguments)
		}
	}
	for _, arguments := range [][]string{
		{"seen"},
		append([]string{"seen"}, hundred...),
		{"seen", "del_x"},
		{"seen", "msg_"},
		{"seen", "msg_x"},
		{"seen", testMessageID + "0"},
		{"seen", "mem_tk55hfyvjfamz6ns6ch13k0ayr"},
		{"seen", testMessageID, "17"},
		{"seen", "--through", "17"},
		{"seen", testMessageID, "--sequence", "17"},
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
	for _, call := range []func() (map[string]any, error){
		func() (map[string]any, error) { return client.inbox(context.Background(), plain, session) },
		func() (map[string]any, error) { return client.show(context.Background(), testMessageID, session) },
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
	want := []string{"/v1/members/mem_h/inbox", "/v1/messages/" + testMessageID}
	if strings.Join(paths[1:], " ") != strings.Join(want, " ") {
		t.Fatalf("paths=%v", paths)
	}
	// Without a human member there is no mailbox, and no request is made.
	paths = nil
	if _, err := client.inbox(context.Background(), plain, chatSession{Handle: "private"}); err == nil || len(paths) != 0 {
		t.Fatalf("memberless inbox err=%v paths=%v", err, paths)
	}
	if attachedChat(chatOptions{command: "show", args: []string{testMessageID}}) {
		t.Fatal("only a notice read acts as the human member")
	}
}

func TestAcknowledgeRequestShapeAndLostResponseRetry(t *testing.T) {
	var bodies [][]byte
	client := &chatAPIClient{intent: chatIntentUse, http: &http.Client{Transport: chatTestTransport(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodPost || request.URL.Path != "/v1/members/mem_h/inbox:seen" ||
			request.Header.Get(chatIntentHeader) != chatIntentPassive {
			t.Errorf("request=%s %s intent=%v", request.Method, request.URL.Path, request.Header.Values(chatIntentHeader))
		}
		body, _ := io.ReadAll(request.Body)
		bodies = append(bodies, body)
		if len(bodies) == 1 {
			return nil, errors.New("lost acknowledgment response")
		}
		return chatTestResponse(`{"items":[{"id":"msg_x","state":"seen","seen_at":"2026-10-11T00:00:00Z"},{"id":"msg_z","state":"not_found"}]}`), nil
	})}}
	result, err := client.seen(context.Background(), []string{"msg_x", "msg_z"}, chatSession{Handle: "private", MemberID: "mem_h"})
	if err != nil || len(bodies) != 2 || !bytes.Equal(bodies[0], bodies[1]) || string(bodies[1]) != `{"ids":["msg_x","msg_z"]}` {
		t.Fatalf("result=%#v err=%v bodies=%q", result, err, bodies)
	}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "seen", result, false); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"msg_x: seen at 2026-10-11T00:00:00Z", "msg_z: not found in your mailbox"} {
		if !strings.Contains(human.String(), expected) {
			t.Errorf("acknowledge output omitted %q: %s", expected, human.String())
		}
	}
}

func TestSendOutputReportsAdmissionWithoutReceipts(t *testing.T) {
	send := map[string]any{"idempotency_key": "key", "idempotency_replayed": false, "message": map[string]any{
		"id": "msg_x", "accepted_sequence": json.Number("7"),
		"read_state": []any{map[string]any{"member_id": "mem_x", "seen_at": nil}, map[string]any{"member_id": "mem_h", "seen_at": nil}},
	}}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "send", send, false); err != nil {
		t.Fatal(err)
	}
	text := human.String()
	for _, expected := range []string{"Sent msg_x at sequence 7 (idempotency key key)", "  mem_x: not seen\n", "  mem_h: not seen\n"} {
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
			map[string]any{"id": "msg_c", "accepted_sequence": json.Number("9"), "created_at": "T9", "sender_member_id": "mem_b", "channel_id": "chn_x", "priority": "urgent", "content": map[string]any{"text": "third"}},
		},
		"has_more": true, "next_after_sequence": json.Number("9"), "unseen_total": json.Number("5"), "unseen_urgent": json.Number("1"), "unread_notices": json.Number("1"),
		"channel_filter": "chn_x",
	}
	var human bytes.Buffer
	if err := writeChatOutput(&human, "inbox", page, false); err != nil {
		t.Fatal(err)
	}
	text := human.String()
	first, third := strings.Index(text, "msg_a T3 from mem_a in chn_x (normal): first"), strings.Index(text, "msg_c T9 from mem_b in chn_x (urgent): third")
	if first < 0 || third < first {
		t.Fatalf("inbox is not one ascending list: %s", text)
	}
	for _, expected := range []string{"Unseen: 5 (1 urgent)", "teamup chat inbox --after 9 --channel chn_x"} {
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
	message := map[string]any{"id": "msg_x", "accepted_sequence": json.Number("4"), "sender_member_id": "mem_a", "recipient_member_ids": []any{"mem_b", "mem_c", "mem_d"}, "content": map[string]any{"text": "hi"},
		"read_state": []any{
			map[string]any{"member_id": "mem_b", "seen_at": nil},
			map[string]any{"member_id": "mem_c", "seen_at": "T7", "replied_at": "T8"},
			map[string]any{"member_id": "mem_d", "seen_at": nil, "reply_state": "notified"},
		}}
	if err := writeChatOutput(&human, "show", message, false); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"msg_x", "mem_b: not seen", "mem_c: seen at T7; replied at T8", "mem_d: not seen; overdue"} {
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

}

func TestWatchPreservesDecodedFrames(t *testing.T) {
	stream := "event: mailbox.wake\ndata: {\"type\":\"mailbox.wake\",\"session_id\":\"ses_x\",\"unread_total\":1}\n\n" +
		"id: 8\nevent: durable.event\ndata: {\"type\":\"message.read_state.updated\",\"resource\":{\"type\":\"message\",\"id\":\"msg_x\"}}\n\n"
	events := make(chan sseEvent, 2)
	if err := readSSE(context.Background(), strings.NewReader(stream), events); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	unknown, durable := <-events, <-events
	if unknown.Event != "mailbox.wake" || durable.Event != "durable.event" {
		t.Fatalf("decoded frames=%+v %+v", unknown, durable)
	}
	var output bytes.Buffer
	if err := writeWatchEvent(&output, durable, false); err != nil || !strings.HasPrefix(output.String(), "8 durable.event ") {
		t.Fatalf("durable line=%q err=%v", output.String(), err)
	}
}
