package copilotbridge

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const bridgeSessionID = "22222222-2222-4222-8222-222222222222"

func TestBridgeAuthenticationBindingToolAndEvidence(t *testing.T) {
	executable := fakeTeamup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge, err := Listen(ctx, Options{TeamupExecutable: executable, Directory: t.TempDir(), Environment: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		_ = bridge.Close(closeCtx)
	})

	configuration := bridge.MCPServer()
	response, err := http.Get(configuration.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("unauthorized status = %d", response.StatusCode)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "bridge-test", Version: "1"}, nil)
	httpClient := &http.Client{Transport: authTransport{token: configuration.Headers[0].Value}}
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: configuration.URL, HTTPClient: httpClient, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	unbound, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	if err != nil || unbound == nil || !unbound.IsError {
		t.Fatalf("unbound bridge result = %#v, %v", unbound, err)
	}
	if err = bridge.Bind(bridgeSessionID); err != nil {
		t.Fatal(err)
	}
	if err = bridge.Bind(bridgeSessionID); err == nil {
		t.Fatal("bridge allowed a second bind")
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, bridgeSessionID) {
		t.Fatalf("tool result = %#v", result)
	}
	evidenceCtx, evidenceCancel := context.WithTimeout(context.Background(), time.Second)
	defer evidenceCancel()
	evidence, err := bridge.AwaitAttach(evidenceCtx)
	if err != nil || evidence.SessionID != bridgeSessionID || evidence.MemberID != "mem_fixture" {
		t.Fatalf("evidence = %#v, %v", evidence, err)
	}
}

type authTransport struct{ token string }

func (transport authTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	clone := request.Clone(request.Context())
	clone.Header.Set("Authorization", transport.token)
	return http.DefaultTransport.RoundTrip(clone)
}

func fakeTeamup(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "teamup")
	script := `#!/bin/sh
set -eu
test "$1" = connector
test "$2" = copilot
if test "$3" = hold; then
  test "$4" = --session-id
  session_id=$5
  printf '{"member_id":"mem_fixture","native_subject":"%s"}\n' "$session_id"
  while IFS= read -r line; do
    id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
    method=$(printf '%s' "$line" | sed -n 's/.*"method":"\([^"]*\)".*/\1/p')
    if test "$method" = status; then
      printf '{"id":%s,"result":{"attached":true,"connected":true,"member_id":"mem_fixture","native_subject":"%s","channel_ids":["chn_global"],"instructions":[],"delivery_methods":[]}}\n' "$id" "$session_id"
    else
      printf '{"id":%s,"result":{}}\n' "$id"
    fi
  done
  exit 0
fi
test "$3" = tool
test "$4" = --session-id
session_id=$5
test "$6" = --method
method=$7
input=$(dd bs=1048576 count=1 2>/dev/null)
test -n "$input"
if test "$method" = status; then
  printf '{"attached":true,"connected":true,"member_id":"mem_fixture","native_subject":"%s","channel_ids":["chn_global"],"instructions":[],"delivery_methods":[]}\n' "$session_id"
else
  printf '{}\n'
fi
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

var _ http.RoundTripper = authTransport{}
var _ io.Writer = (*boundedBuffer)(nil)
