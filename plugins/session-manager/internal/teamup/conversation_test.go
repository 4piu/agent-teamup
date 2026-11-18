package teamup

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestWorkerviewConversationWire(t *testing.T) {
	step := 0
	client := workerClient(t, func(req *http.Request) (*http.Response, error) {
		step++
		switch step {
		case 1:
			if req.Method != http.MethodGet || req.URL.Path != "/v1/hosts/self/conversation-reads" {
				t.Fatalf("poll %s %s", req.Method, req.URL)
			}
			deadline, ok := req.Context().Deadline()
			if !ok || time.Until(deadline) < 25*time.Second {
				t.Fatal("long poll timeout shorter than room wait")
			}
			return response(200, `{"reads":[{"read_id":"read-1","member_id":"member-1","after":"opaque"}]}`), nil
		case 2:
			if req.Method != http.MethodPut || req.URL.Path != "/v1/hosts/self/workers/member-1/activity" {
				t.Fatalf("activity %s %s", req.Method, req.URL)
			}
			raw, _ := io.ReadAll(req.Body)
			if string(raw) != `{"text":null}` {
				t.Fatalf("clear = %s", raw)
			}
		case 3:
			if req.Method != http.MethodPost || req.URL.Path != "/v1/hosts/self/conversation-reads/read-1" {
				t.Fatalf("answer %s %s", req.Method, req.URL)
			}
			var body map[string]any
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			page := body["page"].(map[string]any)
			if v, ok := page["older"]; !ok || v != nil {
				t.Fatalf("older = %#v", page)
			}
			item := page["items"].([]any)[0].(map[string]any)
			if v, ok := item["at"]; !ok || v != nil {
				t.Fatalf("at = %#v", item)
			}
		case 4:
			raw, _ := io.ReadAll(req.Body)
			if string(raw) != `{"error":{"code":"input_invalid","text":"cursor is invalid"}}` {
				t.Fatalf("error = %s", raw)
			}
		default:
			t.Fatalf("request %d", step)
		}
		return response(204, ""), nil
	})
	ctx := context.Background()
	reads, err := client.ConversationReads(ctx)
	if err != nil || len(reads) != 1 || reads[0].After != "opaque" {
		t.Fatalf("reads=%+v err=%v", reads, err)
	}
	if err := client.PutWorkerActivity(ctx, "member-1", nil); err != nil {
		t.Fatal(err)
	}
	p := adapter.HistoryPage{Conversation: "subject", Items: []adapter.HistoryItem{{ID: "id", Kind: "prompt", Text: "hello"}}, Newer: "cursor"}
	if err := client.AnswerConversation(ctx, "read-1", ConversationAnswer{Page: &p}); err != nil {
		t.Fatal(err)
	}
	if err := client.AnswerConversation(ctx, "read-1", ConversationAnswer{Error: &ConversationError{Code: "input_invalid", Text: "cursor is invalid"}}); err != nil {
		t.Fatal(err)
	}
}
