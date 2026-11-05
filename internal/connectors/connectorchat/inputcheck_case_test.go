package connectorchat

import (
	"bytes"
	"context"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"strings"
	"testing"
)

func TestReviewerExplicitLimitCase(t *testing.T) {
	for _, method := range []string{"history", "inbox", "question_batches", "worker_history"} {
		for _, field := range []string{`"Limit":0`, `"limit":1,"Limit":0`} {
			t.Run(method+"/"+field, func(t *testing.T) {
				raw := "{" + field + "}"
				if method == "worker_history" {
					raw = `{"member_id":"mem_test",` + field + "}"
				}
				acquired := 0
				err := RunOneCall(context.Background(), strings.NewReader(raw), &bytes.Buffer{}, method, func(context.Context) (ToolRoom, error) { acquired++; return nil, errors.New("room acquired") })
				if acquired != 0 {
					t.Fatalf("invalid explicit zero reached room: acquisitions=%d, err=%v", acquired, err)
				}
				if err == nil {
					t.Fatal("accepted explicit zero")
				}
			})
		}
	}
}

func TestReviewerMCPCaseFoldControl(t *testing.T) {
	for _, raw := range []string{`{"Limit":0}`, `{"limit":1,"Limit":0}`} {
		t.Run(raw, func(t *testing.T) {
			calls := 0
			server := mcp.NewServer(&mcp.Implementation{Name: "reviewer", Version: "1"}, nil)
			AddCheckedTool(server, &mcp.Tool{Name: "history"}, func(context.Context, *mcp.CallToolRequest, HistoryRequest) (*mcp.CallToolResult, any, error) {
				calls++
				return &mcp.CallToolResult{}, nil, nil
			})
			refusal := connectortest.CallMCP(t, server, nil, "history", raw)
			if refusal == "" || calls != 0 {
				t.Fatalf("refusal=%q calls=%d", refusal, calls)
			}
			t.Logf("MCP refused before handler: %s", refusal)
		})
	}
}

func TestInputCheckCanonicalNames(t *testing.T) {
	for _, method := range []string{"history", "inbox", "question_batches", "worker_history"} {
		for _, field := range []string{`"Limit":1`, `"LIMIT":100`, `"limit":1,"Limit":100`} {
			raw := "{" + field + "}"
			if method == "worker_history" {
				raw = `{"member_id":"mem_test",` + field + "}"
			}
			if err := ValidateToolInput(method, []byte(raw)); err == nil {
				t.Errorf("%s accepted alias %s", method, raw)
			}
		}
		for _, field := range []string{"", `"limit":1`, `"limit":100`} {
			raw := "{" + field + "}"
			if method == "worker_history" {
				raw = `{"member_id":"mem_test"`
				if field != "" {
					raw += "," + field
				}
				raw += "}"
			}
			acquisitions := 0
			reached := errors.New("reached room")
			err := RunOneCall(context.Background(), strings.NewReader(raw), &bytes.Buffer{}, method, func(context.Context) (ToolRoom, error) { acquisitions++; return nil, reached })
			if acquisitions != 1 || !errors.Is(err, reached) {
				t.Errorf("%s valid %s: calls=%d err=%v", method, raw, acquisitions, err)
			}
		}
	}
	for _, raw := range []string{
		`{"idempotency_key":"key","channel_id":"chn_test","recipient_member_ids":["mem_test"],"text":"hi","Format":"text/plain"}`,
		`{"idempotency_key":"key","channel_id":"chn_test","recipient_member_ids":["mem_test"],"text":"hi","question_batch":{"answerer_member_id":"mem_test","questions":[{"id":"q","Prompt":"hello"}]}}`,
	} {
		if err := ValidateToolInput("send", []byte(raw)); err == nil {
			t.Errorf("accepted alias %s", raw)
		}
	}
	// Free-form worker args are room-owned and retain their keys verbatim.
	if err := ValidateToolInput("worker_create", []byte(`{"kind":"create","args":{"Limit":0},"idempotency_key":"key"}`)); err != nil {
		t.Fatal(err)
	}
}
