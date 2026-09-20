package codex

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testThreadID = "123e4567-e89b-12d3-a456-426614174000"

type fakeRoom struct {
	attachment Attachment
	mu         sync.Mutex
	closed     int
}

func (room *fakeRoom) Attachment() Attachment { return room.attachment }
func (room *fakeRoom) Close(context.Context) error {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.closed++
	return nil
}

func TestAttachRequiresMatchingTrustedCanonicalThread(t *testing.T) {
	room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID, ChannelIDs: []string{"chn_global"}}}
	calls := 0
	connector := newConnector(context.Background(), func(_ context.Context, subject string) (Room, error) {
		calls++
		if subject != testThreadID {
			t.Fatalf("factory subject = %q", subject)
		}
		return room, nil
	})
	client := connectTestMCP(t, connector)

	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": testThreadID},
		Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"},
	})
	if err != nil || result.IsError {
		t.Fatalf("attach failed: err=%v result=%+v", err, result)
	}
	if calls != 1 {
		t.Fatalf("factory calls = %d, want 1", calls)
	}

	result, err = client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": testThreadID},
		Arguments: map[string]any{"native_subject": testThreadID, "source": "resume"},
	})
	if err != nil || result.IsError || calls != 1 {
		t.Fatalf("idempotent attach: err=%v result=%+v calls=%d", err, result, calls)
	}

	for name, params := range map[string]*mcp.CallToolParams{
		"missing metadata": {Name: "attach", Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"}},
		"mismatch":         {Name: "attach", Meta: mcp.Meta{"threadId": "223e4567-e89b-12d3-a456-426614174000"}, Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"}},
		"noncanonical":     {Name: "attach", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{"native_subject": "123E4567-E89B-12D3-A456-426614174000", "source": "startup"}},
	} {
		t.Run(name, func(t *testing.T) {
			failed, callErr := client.CallTool(context.Background(), params)
			if callErr != nil {
				t.Fatalf("protocol error: %v", callErr)
			}
			if !failed.IsError {
				t.Fatal("call unexpectedly succeeded")
			}
		})
	}
}

func TestStatusIsBoundToCallingThread(t *testing.T) {
	room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil })
	client := connectTestMCP(t, connector)
	attach, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Meta: mcp.Meta{"threadId": testThreadID},
		Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"},
	})
	if err != nil || attach.IsError {
		t.Fatalf("attach failed: %v %+v", err, attach)
	}
	status, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "status", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{},
	})
	if err != nil || status.IsError {
		t.Fatalf("status failed: %v %+v", err, status)
	}
	wrong, err := client.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "status", Meta: mcp.Meta{"threadId": "223e4567-e89b-12d3-a456-426614174000"}, Arguments: map[string]any{},
	})
	if err != nil || !wrong.IsError {
		t.Fatalf("wrong-thread status: err=%v result=%+v", err, wrong)
	}
}

func TestAttachFailureDoesNotBind(t *testing.T) {
	calls := 0
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("room unavailable")
		}
		return &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID}}, nil
	})
	client := connectTestMCP(t, connector)
	params := &mcp.CallToolParams{Name: "attach", Meta: mcp.Meta{"threadId": testThreadID}, Arguments: map[string]any{"native_subject": testThreadID, "source": "startup"}}
	first, err := client.CallTool(context.Background(), params)
	if err != nil || !first.IsError {
		t.Fatalf("first attach = err %v result %+v", err, first)
	}
	second, err := client.CallTool(context.Background(), params)
	if err != nil || second.IsError || calls != 2 {
		t.Fatalf("second attach = err %v result %+v calls %d", err, second, calls)
	}
}

func connectTestMCP(t *testing.T, connector *Connector) *mcp.ClientSession {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	serverDone := make(chan error, 1)
	go func() { serverDone <- connector.NewServer().Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "codex-profile-test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		cancel()
		<-serverDone
		_ = connector.Close(context.Background())
	})
	return session
}
