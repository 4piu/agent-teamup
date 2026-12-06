package opencode

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AT-345 AG-3: another managed app's connector is this connector under its
// own server name, with the same tools and instruction text; the tools-late
// diagnostic names that app.
func TestManagedServerForAnotherAppKeepsToolsAndInstructions(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_test", NativeSubject: "ses_0123456789abcdefghijklmnop"})
	list := func(name string) (*mcp.InitializeResult, map[string]bool) {
		st, ct := mcp.NewInMemoryTransports()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- managedServerFor(room, t.TempDir(), name).Run(ctx, st) }()
		session, err := mcp.NewClient(&mcp.Implementation{Name: "app-test", Version: "1"}, nil).Connect(ctx, ct, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		defer func() { session.Close(); cancel(); <-done }()
		tools, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, tool := range tools.Tools {
			names[tool.Name] = true
		}
		return session.InitializeResult(), names
	}
	opencode, openNames := list("teamup-opencode")
	other, otherNames := list("teamup-antigravity")
	if other.ServerInfo.Name != "teamup-antigravity" || other.ServerInfo.Version != "1" || opencode.ServerInfo.Name != "teamup-opencode" {
		t.Fatalf("server info %+v / %+v", other.ServerInfo, opencode.ServerInfo)
	}
	if other.Instructions != opencode.Instructions || len(otherNames) != 24 || len(openNames) != 24 {
		t.Fatalf("instructions or tools differ: %d %d", len(otherNames), len(openNames))
	}
	for name := range openNames {
		if !otherNames[name] {
			t.Errorf("missing %s", name)
		}
	}
}

func TestManagedCatalogDiagnosticNamesTheApp(t *testing.T) {
	var got []string
	expired := make(chan time.Time, 1)
	expired <- time.Now()
	err := waitManagedCatalogFor(context.Background(), "Antigravity", make(chan struct{}), expired, func(s string) { got = append(got, s) }, func() error { return nil })
	if err != nil || len(got) != 1 || got[0] != "Teamup's tools weren't listed by Antigravity within 10 s; delivering anyway." {
		t.Fatalf("diagnostic=%q err=%v", got, err)
	}
}

// unansweredLink listens on a private socket, reads the link's hello and never
// answers it, as a host busy in the app's session load would.
func unansweredLink(t *testing.T) (socket string, hello <-chan struct{}) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err = os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket = filepath.Join(dir, "link.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); listener.Close() })
	seen := make(chan struct{}, 1)
	go func() {
		for {
			c, e := listener.Accept()
			if e != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 4096)
				if n, _ := c.Read(buf); n > 0 {
					select {
					case seen <- struct{}{}:
					default:
					}
				}
				<-stop
			}()
		}
	}()
	return socket, seen
}

// serveFirstClient runs the connector with the link unanswered and returns an
// MCP client session on it.
func serveFirstClient(t *testing.T, run func(ctx context.Context, in io.Reader, out io.Writer, launch managedlink.Launch, root string) error) (*mcp.ClientSession, <-chan struct{}) {
	t.Helper()
	socket, hello := unansweredLink(t)
	ctx, cancel := context.WithCancel(context.Background())
	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()
	done := make(chan error, 1)
	launch := managedlink.Launch{Socket: socket, Member: "mem_zvgx9grn9nn3xmggh61qp50dzg", Nonce: strings.Repeat("d", 64), Namespace: "antigravity", Subject: "antigravity:12345678-1234-1234-1234-123456789abc"}
	go func() { done <- run(ctx, toServer, fromServer, launch, t.TempDir()) }()
	t.Cleanup(func() {
		cancel()
		toServer.Close()
		fromClient.Close()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("connector did not stop")
		}
	})
	cctx, ccancel := context.WithTimeout(ctx, 4*time.Second)
	defer ccancel()
	type connected struct {
		session *mcp.ClientSession
		err     error
	}
	got := make(chan connected, 1)
	go func() {
		s, e := mcp.NewClient(&mcp.Implementation{Name: "app-test", Version: "1"}, nil).Connect(cctx, &mcp.IOTransport{Reader: toClient, Writer: fromClient}, nil)
		got <- connected{s, e}
	}()
	var session *mcp.ClientSession
	select {
	case c := <-got:
		if c.err != nil {
			t.Fatalf("connector did not answer MCP while the link was unanswered: %v", c.err)
		}
		session = c.session
	case <-time.After(5 * time.Second):
		t.Fatal("connector did not answer MCP while the link was unanswered")
	}
	t.Cleanup(func() { session.Close() })
	return session, hello
}

// AT-345: Antigravity holds its session load until the connector answers MCP,
// and the host, busy in that load, cannot answer the link's hello. A
// ServeFirst connector answers initialize and tools/list while the link is
// still unanswered.
func TestServeFirstConnectorAnswersMCPBeforeTheLinkOpens(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the managed-link fixture uses the Unix transport; Windows managed links belong to AT-526")
	}
	session, hello := serveFirstClient(t, func(ctx context.Context, in io.Reader, out io.Writer, launch managedlink.Launch, root string) error {
		return RunManagedMCPFor(ctx, in, out, launch, root, ManagedApp{ServerName: "teamup-antigravity", AdapterID: "antigravity-acp", AdapterVersion: "1", SubjectNamespace: "antigravity", AppName: "Antigravity", ServeFirst: true})
	})
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) != 24 {
		t.Fatalf("tools=%v err=%v", tools, err)
	}
	select {
	case <-hello:
	case <-time.After(3 * time.Second):
		t.Fatal("the link was never dialled")
	}
}

// A tool called before the link and the room are up waits a bounded time and
// then says why it has no room yet.
func TestServeFirstToolCallWaitsThenNamesTheCause(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the managed-link fixture uses the Unix transport; Windows managed links belong to AT-526")
	}
	old := roomWaitBound
	roomWaitBound = 300 * time.Millisecond
	t.Cleanup(func() { roomWaitBound = old })
	session, _ := serveFirstClient(t, func(ctx context.Context, in io.Reader, out io.Writer, launch managedlink.Launch, root string) error {
		return RunManagedMCPFor(ctx, in, out, launch, root, ManagedApp{ServerName: "teamup-antigravity", AdapterID: "antigravity-acp", AdapterVersion: "1", SubjectNamespace: "antigravity", AppName: "Antigravity", ServeFirst: true})
	})
	start := time.Now()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	elapsed := time.Since(start)
	if err != nil || !result.IsError || len(result.Content) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if text != "Teamup's room isn't connected yet; still waiting for the host." || elapsed < 250*time.Millisecond {
		t.Fatalf("text=%q after %v", text, elapsed)
	}
}

func TestLateRoomWaitsForTheOpenAndKeepsItsError(t *testing.T) {
	old := roomWaitBound
	roomWaitBound = 200 * time.Millisecond
	t.Cleanup(func() { roomWaitBound = old })
	boom := errors.New("Managed link refused: stale_launch.")
	pending := make(chan struct{})
	late := &lateRoom{opened: pending, room: func() (persistentRoom, error) { return nil, boom }}
	start := time.Now()
	if _, err := late.get(context.Background()); err != errRoomPending || time.Since(start) < 150*time.Millisecond {
		t.Fatalf("pending: %v after %v", err, time.Since(start))
	}
	failed := make(chan struct{})
	close(failed)
	late = &lateRoom{opened: failed, room: func() (persistentRoom, error) { return nil, boom }}
	if _, err := late.get(context.Background()); err != boom {
		t.Fatalf("failed open: %v", err)
	}
	// An open that finishes as the wait ends keeps its own error.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := late.get(cancelled); err != boom {
		t.Fatalf("open finished with the wait: %v", err)
	}
}
