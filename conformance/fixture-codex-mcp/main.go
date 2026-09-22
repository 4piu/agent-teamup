// fixture-codex-mcp is an independent standard-library MCP peer used to test
// the binding-scoped session-manager proxy.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"
)

const maximumLine = 1 << 20

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	} `json:"params"`
}

func main() {
	mode := flag.String("mode", "success", "fixture response mode")
	memberID := flag.String("member-id", "mem_00000000000000000000000000", "successful member ID")
	nativeSubject := flag.String("native-subject", "123e4567-e89b-12d3-a456-426614174000", "successful native subject")
	requireNativeArgument := flag.Bool("require-native-argument", false, "require tools/call native_subject to match")
	evidenceFile := flag.String("evidence-file", "", "optional absolute tools/call evidence path")
	delay := flag.Duration("delay", 0, "delay before response")
	flag.Parse()

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), maximumLine)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var value request
		if json.Unmarshal(scanner.Bytes(), &value) != nil || value.JSONRPC != "2.0" || value.Method == "" {
			continue
		}
		if len(value.ID) == 0 {
			continue
		}
		if *delay > 0 {
			time.Sleep(*delay)
		}
		switch value.Method {
		case "initialize":
			_ = encoder.Encode(map[string]any{
				"jsonrpc": "2.0", "id": value.ID,
				"result": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "teamup-mcp-fixture", "version": "1"},
				},
			})
			continue
		case "tools/list":
			_ = encoder.Encode(map[string]any{
				"jsonrpc": "2.0", "id": value.ID,
				"result": map[string]any{"tools": []any{map[string]any{
					"name": "attach", "description": "Attach this exact native conversation to the Teamup fixture.",
					"inputSchema": map[string]any{
						"type": "object", "additionalProperties": false,
						"properties": map[string]any{"native_subject": map[string]any{"type": "string", "description": "Exact native session UUID"}},
						"required":   []string{"native_subject"},
					},
				}}},
			})
			continue
		}
		if value.Method != "tools/call" || value.Params.Name != "attach" {
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": value.ID, "result": map[string]any{}})
			continue
		}
		argument, _ := value.Params.Arguments["native_subject"].(string)
		if *requireNativeArgument && argument != *nativeSubject {
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": value.ID, "error": map[string]any{"code": -32602, "message": "native subject mismatch"}})
			continue
		}
		if *evidenceFile != "" {
			evidence, _ := json.Marshal(map[string]any{"method": "tools/call", "tool": "attach", "native_subject": argument})
			if err := os.WriteFile(*evidenceFile, append(evidence, '\n'), 0o600); err != nil {
				os.Exit(4)
			}
		}
		switch *mode {
		case "success", "delayed-success":
			_ = encoder.Encode(success(value.ID, *memberID, *nativeSubject))
		case "subject-mismatch":
			_ = encoder.Encode(success(value.ID, *memberID, "223e4567-e89b-12d3-a456-426614174000"))
		case "member-malformed":
			_ = encoder.Encode(success(value.ID, "mem_not_canonical", *nativeSubject))
		case "error":
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": value.ID, "error": map[string]any{"code": -32000, "message": "fixture failure"}})
		case "malformed-result":
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": value.ID, "result": map[string]any{"structuredContent": map[string]any{"attached": "yes", "member_id": *memberID, "native_subject": *nativeSubject}}})
		case "malformed-json":
			_, _ = fmt.Fprintf(os.Stdout, "{not-json}\n")
		case "id-mismatch":
			_ = encoder.Encode(success(json.RawMessage("999"), *memberID, *nativeSubject))
		case "hang":
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "method": "fixture/hanging"})
			for {
				time.Sleep(time.Hour)
			}
		case "eof":
			return
		default:
			os.Exit(2)
		}
	}
	if err := scanner.Err(); err != nil {
		os.Exit(3)
	}
}

func success(id json.RawMessage, memberID, nativeSubject string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0", "id": id,
		"result": map[string]any{
			"content": []any{map[string]any{"type": "text", "text": "attached"}}, "isError": false,
			"structuredContent": map[string]any{
				"attached": true, "member_id": memberID, "native_subject": nativeSubject,
			},
		},
	}
}
