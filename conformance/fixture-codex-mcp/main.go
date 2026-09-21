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
		Name string `json:"name"`
	} `json:"params"`
}

func main() {
	mode := flag.String("mode", "success", "fixture response mode")
	memberID := flag.String("member-id", "mem_00000000000000000000000000", "successful member ID")
	nativeSubject := flag.String("native-subject", "123e4567-e89b-12d3-a456-426614174000", "successful native subject")
	delay := flag.Duration("delay", 0, "delay before response")
	flag.Parse()

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), maximumLine)
	encoder := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var value request
		if json.Unmarshal(scanner.Bytes(), &value) != nil || value.JSONRPC != "2.0" || len(value.ID) == 0 || value.Method == "" {
			continue
		}
		if *delay > 0 {
			time.Sleep(*delay)
		}
		if value.Method != "tools/call" || value.Params.Name != "attach" {
			_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": value.ID, "result": map[string]any{}})
			continue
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
			"content": []any{}, "isError": false,
			"structuredContent": map[string]any{
				"attached": true, "member_id": memberID, "native_subject": nativeSubject,
			},
		},
	}
}
