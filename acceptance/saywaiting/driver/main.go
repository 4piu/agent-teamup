// Model-free MCP client: every tool call reaches the production Claude connector.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"os"
	"os/exec"
	"strings"
	"time"
)

func main() {
	cmd := exec.Command(os.Args[1], "connector", "claude", "mcp")
	cmd.Dir = os.Args[2]
	cmd.Env = os.Environ()
	cmd.Stderr = os.Stderr
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "saywaiting-real-hooks", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	cancel()
	if err != nil {
		panic(err)
	}
	defer session.Close()
	scanner := bufio.NewScanner(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var request struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			panic(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: request.Name, Arguments: request.Arguments})
		cancel()
		if err != nil {
			enc.Encode(map[string]any{"error": err.Error()})
			continue
		}
		var parts []string
		for _, part := range result.Content {
			if text, ok := part.(*mcp.TextContent); ok {
				parts = append(parts, text.Text)
			}
		}
		if err := enc.Encode(map[string]any{"is_error": result.IsError, "text": strings.Join(parts, "\n")}); err != nil {
			panic(fmt.Sprint(err))
		}
	}
	if err := scanner.Err(); err != nil {
		panic(err)
	}
}
