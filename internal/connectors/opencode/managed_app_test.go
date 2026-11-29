package opencode

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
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

// AT-345: Antigravity holds its session load until the connector answers MCP,
// and the host, busy in that load, cannot answer the link's hello. A
// ServeFirst connector answers initialize and tools/list while the link is
// still unanswered.
func TestServeFirstConnectorAnswersMCPBeforeTheLinkOpens(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sf")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err = os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "link.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err = os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	hello := make(chan struct{}, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() { // reads the hello and never answers it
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
					case hello <- struct{}{}:
					default:
					}
				}
				<-stop
			}()
		}
	}()
	run := func(serveFirst bool) (listed bool) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		toServer, fromClient := io.Pipe()
		toClient, fromServer := io.Pipe()
		done := make(chan error, 1)
		launch := managedlink.Launch{Socket: socket, Member: "mem_zvgx9grn9nn3xmggh61qp50dzg", Nonce: strings.Repeat("d", 64), Namespace: "antigravity", Subject: "antigravity:12345678-1234-1234-1234-123456789abc"}
		app := ManagedApp{ServerName: "teamup-antigravity", AdapterID: "antigravity-acp", AdapterVersion: "1", SubjectNamespace: "antigravity", AppName: "Antigravity", ServeFirst: serveFirst}
		go func() { done <- RunManagedMCPFor(ctx, toServer, fromServer, launch, t.TempDir(), app) }()
		answered := make(chan bool, 1)
		go func() {
			cctx, ccancel := context.WithTimeout(ctx, 3*time.Second)
			defer ccancel()
			session, e := mcp.NewClient(&mcp.Implementation{Name: "app-test", Version: "1"}, nil).Connect(cctx, &mcp.IOTransport{Reader: toClient, Writer: fromClient}, nil)
			if e != nil {
				t.Logf("connect: %v", e)
				answered <- false
				return
			}
			tools, e := session.ListTools(cctx, nil)
			if e != nil {
				t.Logf("list(serveFirst=%v): %v", serveFirst, e)
			}
			answered <- e == nil && len(tools.Tools) == 24
			session.Close()
		}()
		select {
		case listed = <-answered:
		case <-time.After(4 * time.Second):
		}
		cancel()
		toServer.Close()
		fromClient.Close()
		select {
		case e := <-done:
			t.Logf("connector(serveFirst=%v) ended: %v", serveFirst, e)
		case <-time.After(20 * time.Second):
			t.Error("connector did not stop")
		}
		return listed
	}
	if !run(true) {
		t.Fatal("ServeFirst connector did not list its tools while the link was unanswered")
	}
	select {
	case <-hello:
	default:
		t.Fatal("the link was never dialled")
	}
}
