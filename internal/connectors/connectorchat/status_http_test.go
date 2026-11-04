package connectorchat

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A-5: a pipe-backed HTTP peer lets the fake clock cover both an unanswered
// request and a response whose headers arrive but whose body never finishes.
func TestStatusHTTPHeaderAndBodyDeadline(t *testing.T) {
	for _, headers := range []bool{false, true} {
		name := "no headers"
		if headers {
			name = "unfinished body"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clientConn, serverConn := net.Pipe()
				serverDone := make(chan struct{})
				go func() {
					defer close(serverDone)
					defer serverConn.Close()
					req, err := http.ReadRequest(bufio.NewReader(serverConn))
					if err != nil {
						return
					}
					defer req.Body.Close()
					if headers {
						if _, err := io.WriteString(serverConn, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n"); err != nil {
							return
						}
					}
					// Keep the connection open until cancellation closes the client's side.
					_, _ = io.Copy(io.Discard, serverConn)
				}()
				transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }}
				defer transport.CloseIdleConnections()
				client := &http.Client{Transport: transport}
				caller, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				started := time.Now()
				result, _, err := RunStatus(caller, func(ctx context.Context, bound *StatusBound) (*mcp.CallToolResult, any, error) {
					// Consume the allowed connection wait, then share the room-read budget.
					time.Sleep(30 * time.Second)
					bound.Reads()
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://room/status", nil)
					if err != nil {
						return nil, nil, err
					}
					response, err := client.Do(req)
					if err != nil {
						return nil, nil, err
					}
					defer response.Body.Close()
					_, err = io.ReadAll(response.Body)
					return nil, nil, err
				})
				if err != nil || statusText(t, result) != StatusUnreachable {
					t.Fatalf("answer=%+v error=%v", result, err)
				}
				if elapsed := time.Since(started); elapsed != 40*time.Second {
					t.Fatalf("elapsed=%v, want 40s", elapsed)
				}
				<-serverDone
			})
		})
	}
}
