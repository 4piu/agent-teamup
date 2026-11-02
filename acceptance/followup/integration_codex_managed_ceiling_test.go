//go:build acceptance && p62a

package followup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// P4 R-52/C-15, Alice's931f747 replacement for the retired driver probe.
// A transparent WebSocket observer records the real host/native boundary.
// Only inference is loopback; native metadata and receipts are never fabricated.
func TestIntegrationManagedCodexPlannerCeiling(t *testing.T) {
	var mu sync.Mutex
	var requests [][]byte
	p62RoomHook = func(f *fixture, r *p62Room, section, templates map[string]any) {
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			body, err := io.ReadAll(io.LimitReader(req.Body, 4<<20))
			if err != nil {
				http.Error(w, "read", 400)
				return
			}
			mu.Lock()
			requests = append(requests, body)
			n := len(requests)
			mu.Unlock()
			_ = os.WriteFile(filepath.Join(f.root, fmt.Sprintf("provider-request-%d.json", n)), body, 0600)
			if !strings.HasSuffix(req.URL.Path, "/responses") || n > 8 {
				http.Error(w, "unexpected request", 400)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			for _, event := range []string{
				`{"type":"response.created","response":{"id":"resp_owned","object":"response","status":"in_progress","output":[]}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_owned","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
				`{"type":"response.content_part.added","item_id":"msg_owned","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
				`{"type":"response.output_text.delta","item_id":"msg_owned","output_index":0,"content_index":0,"delta":"OK"}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_owned","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"OK","annotations":[]}]}}`,
				`{"type":"response.completed","response":{"id":"resp_owned","object":"response","status":"completed","output":[{"id":"msg_owned","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"OK","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
			} {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
			}
		}))
		t.Cleanup(provider.Close)
		var cfg struct {
			MCP map[string]any `toml:"mcp_servers"`
		}
		data, err := os.ReadFile(filepath.Join(r.codexHome, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		if err = toml.Unmarshal(data, &cfg); err != nil {
			t.Fatal(err)
		}
		opts := []string{}
		for name := range cfg.MCP {
			opts = append(opts, "-c", "mcp_servers."+name+".enabled=false")
		}
		opts = append(opts, "-c", `model_provider="owned_native"`, "-c", `model_providers.owned_native={name="Owned loopback",base_url="`+provider.URL+`/v1",env_key="OWNED_NATIVE_API_KEY",wire_api="responses",requires_openai_auth=false}`, "-c", `approval_policy="never"`, "-c", `sandbox_mode="read-only"`, "-c", "projects."+fmt.Sprintf("%q", r.work)+`.trust_level="trusted"`)
		real, err := os.ReadFile(filepath.Join(r.wrapper, "real-codex"))
		if err != nil {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(opts)
		shim := filepath.Join(r.wrapper, "native-loopback")
		script := fmt.Sprintf("#!/usr/bin/python3\nimport os,sys,json\nos.environ['OWNED_NATIVE_API_KEY']='owned-loopback-only'\nreal=%q\nos.execv(real,[real]+sys.argv[1:]+json.loads(%q))\n", strings.TrimSpace(string(real)), string(encoded))
		for path, body := range map[string][]byte{shim: []byte(script), filepath.Join(r.wrapper, "real-codex"): []byte(shim), filepath.Join(r.wrapper, "gate-on"): []byte("1"), filepath.Join(r.wrapper, "observe-only"): []byte("1")} {
			mode := os.FileMode(0600)
			if path == shim {
				mode = 0700
			}
			if err = os.WriteFile(path, body, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer func() { p62RoomHook = nil }()
	r := newP62Room(t)
	m := r.createCodex("planner-ceiling", "auto")
	thread := r.thread(m)
	var current struct {
		Revision string `json:"revision"`
	}
	r.f.do("GET", "/v1/config", r.owner, nil).decode(t, &current)
	settings := map[string]any{"normal_delay_ms": 5000, "max_message_bytes": 262144, "max_tool_result_bytes": 1048576, "land_message_bytes": 262144, "land_batch_bytes": 262144, "land_message_count": 10}
	if v := r.f.do("PUT", "/v1/config/settings", r.owner, map[string]any{"expected_revision": current.Revision, "values": settings}); v.Status != 200 {
		t.Fatalf("ceiling settings %d %s", v.Status, v.Body)
	}
	// All public IDs have fixed widths. This published wire envelope and P4
	// presentation account for the bytes surrounding the one whole plain body;
	// the actual observed native prompt independently checks the size and bytes.
	batch := "bat_" + strings.Repeat("0", 26)
	prefix := "Teamup mail: 1 message · batch " + batch + "\nInstructions changed (room revision 1). Read them with read_instructions.\n\n— msg_" + strings.Repeat("0", 26) + " · #global (" + r.channel + ") · Owner (mem_" + strings.Repeat("0", 26) + ") · 00:00\n"
	envelope := func(prompt string) []byte {
		b, _ := json.Marshal(map[string]any{"type": "land", "request_id": "00000000-0000-4000-8000-000000000000", "batch_id": batch, "priority": "normal", "prompt": prompt})
		return b
	}
	padding := 262144 - len(envelope(prefix))
	body := "CEILING-BEGIN-" + strings.Repeat("Z", padding-len("CEILING-BEGIN--CEILING-END")) + "-CEILING-END"
	if len(envelope(prefix+body)) != 262144 {
		t.Fatal("fixture envelope does not fill ceiling")
	}
	msg := r.f.post(r.person, r.channel, m, body, nil)
	r.f.waitFor(30*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, b := range requests {
			if bytes.Contains(b, []byte(msg.ID)) {
				return true
			}
		}
		return false
	}, "whole planner batch reaches actual native inference")
	r.waitIdle(m, 30*time.Second)
	data, err := os.ReadFile(filepath.Join(r.wrapper, "gate-record.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var turns []map[string]any
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var row struct {
			Event string         `json:"event"`
			Frame map[string]any `json:"frame"`
		}
		if json.Unmarshal(line, &row) != nil {
			continue
		}
		if row.Event == "native_request" && row.Frame["method"] == "turn/start" {
			raw, _ := json.Marshal(row.Frame)
			if bytes.Contains(raw, []byte(msg.ID)) {
				turns = append(turns, row.Frame)
			}
		}
	}
	if len(turns) != 1 {
		t.Fatalf("mail turn/start count=%d want1", len(turns))
	}
	params := turns[0]["params"].(map[string]any)
	if params["threadId"] != thread {
		t.Fatalf("wrong native root %v", params["threadId"])
	}
	input := params["input"].([]any)
	if len(input) != 1 {
		t.Fatalf("input items %d", len(input))
	}
	prompt := input[0].(map[string]any)["text"].(string)
	if strings.Count(prompt, msg.ID) != 1 || !strings.HasSuffix(prompt, body) {
		t.Fatal("native turn lost item ID or body bytes")
	}
	at := strings.Index(prompt, "batch ")
	if at < 0 {
		t.Fatal("missing batch ID")
	}
	batch = strings.Fields(prompt[at+6:])[0]
	if size := len(envelope(prompt)); size != 262144 {
		t.Fatalf("actual planner envelope=%d want262144", size)
	}
	mu.Lock()
	copies := append([][]byte(nil), requests...)
	mu.Unlock()
	landed := 0
	for _, raw := range copies {
		var request any
		if json.Unmarshal(raw, &request) != nil {
			t.Fatal("inference JSON")
		}
		var found bool
		var walk func(any)
		walk = func(v any) {
			switch x := v.(type) {
			case string:
				if strings.Contains(x, msg.ID) && strings.HasSuffix(x, body) {
					found = true
				}
			case []any:
				for _, y := range x {
					walk(y)
				}
			case map[string]any:
				for _, y := range x {
					walk(y)
				}
			}
		}
		walk(request)
		if found {
			landed++
		}
	}
	if landed != 1 {
		t.Fatalf("intact actual inference inputs %d want1", landed)
	}
	r.f.waitFor(5*time.Second, func() bool {
		var v struct {
			ReadState []struct {
				Member  string  `json:"member_id"`
				Seen    *string `json:"seen_at"`
				Reply   *string `json:"reply_state"`
				Replied *string `json:"replied_at"`
			} `json:"read_state"`
		}
		r.f.do("GET", "/v1/messages/"+msg.ID, r.person, nil).decode(t, &v)
		for _, s := range v.ReadState {
			if s.Member == m {
				return s.Seen != nil && s.Reply == nil && s.Replied == nil
			}
		}
		return false
	}, "Seen follows actual native turn; no acknowledgement")
	t.Logf("planner envelope262144; actual native JSON-RPC bytes=%d; body bytes=%d; one native mail turn; one intact loopback input; Seen/noack", len(mustManagedJSON(turns[0])), len(body))
}
func mustManagedJSON(v any) []byte { b, _ := json.Marshal(v); return b }
