package connectorchat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMailboxMCPSizerMatchesActualProtocolReplies(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			implementation := mcp.Implementation{Name: "teamup-encoding-probe", Version: "1", Title: "Probe <>&"}
			text := "quotes: \"\\; HTML: <>&; control: \x01; Unicode: é\u2028\n"
			measured := make(chan int, 1)
			server := mcp.NewServer(&implementation, nil)
			mcp.AddTool(server, &mcp.Tool{Name: "probe"}, func(_ context.Context, request *mcp.CallToolRequest, _ EmptyInput) (*mcp.CallToolResult, any, error) {
				size, err := MailboxMCPTextSizer(request, implementation)(text)
				if err != nil {
					return nil, nil, err
				}
				measured <- size
				return MailboxMCPText(text)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			inputReader, inputWriter := io.Pipe()
			outputReader, outputWriter := io.Pipe()
			done := make(chan error, 1)
			go func() { done <- server.Run(ctx, &mcp.IOTransport{Reader: inputReader, Writer: outputWriter}) }()
			t.Cleanup(func() { cancel(); _ = inputWriter.Close(); _ = outputReader.Close(); <-done })
			responses := bufio.NewReader(outputReader)
			write := func(value any) {
				t.Helper()
				if err := json.NewEncoder(inputWriter).Encode(value); err != nil {
					t.Fatal(err)
				}
			}
			read := func() map[string]json.RawMessage {
				t.Helper()
				line, err := responses.ReadBytes('\n')
				if err != nil {
					t.Fatal(err)
				}
				var envelope map[string]json.RawMessage
				if err := json.Unmarshal(line, &envelope); err != nil {
					t.Fatal(err)
				}
				return envelope
			}
			// The old protocol needs its handshake. New-protocol calls carry
			// their own capabilities and version; no initialize is sent.
			meta := mcp.Meta{}
			if version == "2025-11-25" {
				write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": version, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "probe", "version": "1"}}})
				if response := read(); response["error"] != nil {
					t.Fatalf("initialize: %s", response["error"])
				}
				write(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
			} else {
				meta[mcp.MetaKeyProtocolVersion] = version
				meta[mcp.MetaKeyClientCapabilities] = map[string]any{}
			}
			write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": "probe", "arguments": map[string]any{}, "_meta": meta}})
			response := read()
			if response["error"] != nil {
				t.Fatalf("call: %s", response["error"])
			}
			actual := response["result"]
			if want := <-measured; want != len(actual) {
				t.Fatalf("measured %d, actual %d: %s", want, len(actual), actual)
			}
			var result mcp.CallToolResult
			if err := json.Unmarshal(actual, &result); err != nil {
				t.Fatal(err)
			}
			if result.StructuredContent != nil || len(result.Content) != 1 || result.Content[0].(*mcp.TextContent).Text != text {
				t.Fatalf("changed result: %+v", result)
			}
			if !bytes.Contains(actual, []byte(`\u003c`)) || strings.Contains(string(actual), "structuredContent") {
				t.Fatalf("encoder behavior changed: %s", actual)
			}
		})
	}
}
