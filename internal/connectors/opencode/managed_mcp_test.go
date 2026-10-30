package opencode

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"testing"
)

func TestP63ManagedToolCatalog(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_test", NativeSubject: "ses_0123456789abcdefghijklmnop"})
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- managedServer(room, t.TempDir()).Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "p63-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range list.Tools {
		names[tool.Name] = true
	}
	if len(names) != 24 || names["attach"] {
		t.Fatalf("managed tools=%v", names)
	}
	expected := []string{"status", "room_snapshot", "read_instructions", "history", "inbox", "message", "send", "leave", "react_add", "react_remove", "question_batch_submit", "question_batch_withdraw", "question_batches"}
	expected = append(expected, connectorchat.RoomAdminTools...)
	for _, name := range expected {
		if !names[name] {
			t.Errorf("missing %s", name)
		}
	}
}
