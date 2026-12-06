package copilot

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestManagedHTTPAuthBoundary(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	token := strings.Repeat("a", 64)
	h := managedHTTPHandler(server, "127.0.0.1:12345", token)
	for _, tc := range []struct {
		name, host, remote, path, auth string
		denied                         bool
	}{
		{"allowed", "127.0.0.1:12345", "127.0.0.1:12346", "/mcp", "Bearer " + token, false},
		{"no bearer", "127.0.0.1:12345", "127.0.0.1:12346", "/mcp", "", true},
		{"wrong bearer", "127.0.0.1:12345", "127.0.0.1:12346", "/mcp", "Bearer " + strings.Repeat("b", 64), true},
		{"wrong port", "127.0.0.1:9", "127.0.0.1:12346", "/mcp", "Bearer " + token, true},
		{"remote", "127.0.0.1:12345", "127.0.0.2:12346", "/mcp", "Bearer " + token, true},
		{"hostname", "localhost:12345", "127.0.0.1:12346", "/mcp", "Bearer " + token, true},
		{"wrong path", "127.0.0.1:12345", "127.0.0.1:12346", "/else", "Bearer " + token, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://"+tc.host+tc.path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
			r.Host = tc.host
			r.RemoteAddr = tc.remote
			r.Header.Set("Authorization", tc.auth)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json, text/event-stream")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if tc.denied && w.Code != 404 || !tc.denied && w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
		})
	}
}
func TestManagedCatalogBeforeDeliveryAndTimeout(t *testing.T) {
	for _, expired := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		listed := make(chan struct{})
		timer := make(chan time.Time)
		if expired {
			close(timer)
		} else {
			close(listed)
		}
		diagnostics := 0
		starts := 0
		if err := waitManagedCatalog(ctx, listed, timer, func(string) { diagnostics++ }, func() error { starts++; return nil }); err != nil {
			t.Fatal(err)
		}
		cancel()
		if starts != 1 || expired && diagnostics != 1 || !expired && diagnostics != 0 {
			t.Fatalf("starts=%d diagnostics=%d", starts, diagnostics)
		}
	}
}
func TestManagedToolCatalog(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	server := managedServer(nil)
	catalogued := managedCatalogued(server)
	a, b := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 24 {
		t.Fatalf("tools=%d", len(tools.Tools))
	}
	select {
	case <-catalogued:
	default:
		t.Fatal("catalog not observed")
	}
	for _, tool := range tools.Tools {
		if method := managedMethod(tool.Name); !strings.HasPrefix(method, "chat.") {
			t.Fatalf("tool %s -> %s", tool.Name, method)
		}
	}
}
func TestManagedURLPublishedBeforeHostLink(t *testing.T) {
	// An invalid host link must fail only after the URL was printed.
	var out strings.Builder
	err := RunManagedMCP(context.Background(), &out, managedlink.Launch{}, strings.Repeat("a", 64), "/project")
	if err == nil {
		t.Fatal("expected invalid link")
	}
	var line struct {
		URL string `json:"url"`
	}
	if json.Unmarshal([]byte(out.String()), &line) != nil || !strings.HasPrefix(line.URL, "http://127.0.0.1:") {
		t.Fatalf("URL not published: %q", out.String())
	}
}

func TestManagedCatalogServedBeforeHostWelcome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the managed-link fixture uses the Unix transport; Windows managed links belong to AT-526")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	directory, err := os.MkdirTemp("", "cp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(directory) })
	socket := filepath.Join(directory, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := os.Chmod(socket, 0600); err != nil {
		t.Fatal(err)
	}
	hello := make(chan struct{})
	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = bufio.NewReader(conn).ReadBytes('\n')
		close(hello)
		<-ctx.Done()
	}()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	done := make(chan error, 1)
	token := strings.Repeat("c", 64)
	go func() {
		done <- RunManagedMCP(ctx, writer, managedlink.Launch{Socket: socket, Member: "mem_zvgx9grn9nn3xmggh61qp50dzg", Nonce: strings.Repeat("d", 64), Namespace: "copilot", Subject: "12345678-1234-1234-1234-123456789abc"}, token, "/project")
	}()
	line, err := bufio.NewReader(reader).ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var endpoint struct {
		URL string `json:"url"`
	}
	if err = json.Unmarshal(line, &endpoint); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hello:
	case err := <-done:
		t.Fatalf("child stopped before hello: %v", err)
	case <-ctx.Done():
		t.Fatal("host hello not reached")
	}
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	} {
		req, err := http.NewRequestWithContext(ctx, "POST", endpoint.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("catalog response=%d %s", response.StatusCode, data)
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("child did not stop")
	}
	<-peerDone
}
