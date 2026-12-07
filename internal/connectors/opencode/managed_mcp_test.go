package opencode

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManagedToolCatalog(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_test", NativeSubject: "ses_0123456789abcdefghijklmnop"})
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- managedServer(room, t.TempDir()).Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "managed-mcp-fixture", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	const wantInstructions = "Teamup is a project chatroom. Send returns at durable admission. Whole-message presentation marks Seen. Call status or a read-only Teamup tool before mutating chat state. Channel instruction changes arrive with successful room-tool results where they fit."
	if got := session.InitializeResult().Instructions; got != wantInstructions {
		t.Errorf("initialize instructions = %q; want %q", got, wantInstructions)
	}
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

func TestManagedDeliveryWaitsForCatalog(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_test", NativeSubject: "ses_0123456789abcdefghijklmnop"})
	server := managedServer(room, t.TempDir())
	catalogued := managedCatalogued(server)
	st, ct := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, st) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "managed-delivery-fixture", Version: "1"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	started := make(chan struct{}, 1)
	deliveryDone := make(chan error, 1)
	go func() {
		deliveryDone <- waitManagedCatalog(ctx, catalogued, make(chan time.Time), func(string) {}, func() error { started <- struct{}{}; return nil })
	}()
	select {
	case <-started:
		t.Fatal("delivery started before tools/list")
	case <-time.After(20 * time.Millisecond):
	}
	if _, err := session.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("successful tools/list did not start delivery")
	}
	if err := <-deliveryDone; err != nil {
		t.Fatal(err)
	}
}

func TestManagedCatalogFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	if _, err := project.Init(ctx, root); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	room := new(localroom.Room)
	defer room.Close(context.Background())
	expired := make(chan time.Time, 1)
	expired <- time.Now()
	calls := 0
	err := waitManagedCatalog(ctx, make(chan struct{}), expired, room.LogDiagnostic, func() error { calls++; return nil })
	if err != nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
	path := filepath.Join(root, ".teamup/logs/connectors", "unattached.log")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected one diagnostic, got %s", raw)
	}
	_, text, ok := strings.Cut(lines[0], " ")
	const want = "Teamup's tools weren't listed by OpenCode within 10 s; delivering anyway."
	if !ok || text != want {
		t.Fatalf("diagnostic=%q", raw)
	}
	if got := room.RecentProblems(); len(got) != 1 || !strings.HasSuffix(got[0], want) {
		t.Fatalf("recent=%q", got)
	}
}

func TestFailedCatalogDoesNotReleaseDelivery(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{})
	server := managedServer(room, t.TempDir())
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				return nil, errors.New("injected catalog failure")
			}
			return next(ctx, method, request)
		}
	})
	catalogued := managedCatalogued(server)
	st, ct := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, st) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "managed-catalog-failure", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { session.Close(); cancel(); <-done }()
	if _, err := session.ListTools(ctx, nil); err == nil {
		t.Fatal("injected list failure was ignored")
	}
	select {
	case <-catalogued:
		t.Fatal("failed tools/list released delivery")
	default:
	}
}
