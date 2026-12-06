package antigravity

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// AT-345 A-2: agy holds session/load until the connector answers MCP, and the
// host cannot answer the link's hello until that load returns. RunManagedMCP
// must therefore list its 24 tools while the hello is unanswered.
func TestRunManagedMCPListsToolsWhileTheLinkIsUnanswered(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the managed-link fixture uses the Unix transport; Windows managed links belong to AT-526")
	}
	dir, err := os.MkdirTemp("", "ag")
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
	if err = os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	defer close(stop)
	defer listener.Close()
	go func() { // reads the hello, never answers it
		for {
			c, e := listener.Accept()
			if e != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = c.Read(make([]byte, 4096))
				<-stop
			}()
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()
	done := make(chan error, 1)
	launch := managedlink.Launch{Socket: socket, Member: "mem_zvgx9grn9nn3xmggh61qp50dzg", Nonce: strings.Repeat("d", 64), Namespace: SubjectNamespace, Subject: "antigravity:12345678-1234-1234-1234-123456789abc"}
	go func() { done <- RunManagedMCP(ctx, toServer, fromServer, launch, t.TempDir()) }()
	defer func() {
		cancel()
		toServer.Close()
		fromClient.Close()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("connector did not stop")
		}
	}()
	cctx, ccancel := context.WithTimeout(ctx, 4*time.Second)
	defer ccancel()
	type connected struct {
		session *mcp.ClientSession
		err     error
	}
	got := make(chan connected, 1)
	go func() {
		s, e := mcp.NewClient(&mcp.Implementation{Name: "ag-test", Version: "1"}, nil).Connect(cctx, &mcp.IOTransport{Reader: toClient, Writer: fromClient}, nil)
		got <- connected{s, e}
	}()
	var session *mcp.ClientSession
	select {
	case c := <-got:
		if c.err != nil {
			t.Fatalf("no MCP answer while the link was unanswered: %v", c.err)
		}
		session = c.session
	case <-time.After(5 * time.Second):
		t.Fatal("no MCP answer while the link was unanswered")
	}
	defer session.Close()
	tools, err := session.ListTools(cctx, nil)
	if err != nil || len(tools.Tools) != 24 || session.InitializeResult().ServerInfo.Name != ServerName {
		t.Fatalf("tools=%v err=%v", tools, err)
	}
}
