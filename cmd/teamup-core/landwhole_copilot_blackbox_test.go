//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// LANDWHOLE A-5 (L-2, L-5), Copilot own session: capacity 196 608 bytes. Ten
// messages of 16 000 bytes land whole; then twenty (land_message_count 20): as
// many whole as fit the route, the rest counted, nothing cut, and no
// "accepts at most" diagnostic.
func TestLandwholeA5CopilotCapacity(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "lw-copilot")
	harness.deferDown(t, projectPath)
	setConfigInt(t, projectPath, "normal_delay_ms", 3000)
	setConfigInt(t, projectPath, "fetch_interval_ms", 2000)
	setConfigInt(t, projectPath, "max_tool_result_bytes", 1<<20) // room rule: at least one whole message receipt
	setConfigInt(t, projectPath, "max_message_bytes", 262144)
	setConfigInt(t, projectPath, "land_message_count", 20)
	harness.mustRun(t, projectPath, "connector", "copilot", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")
	peer := startCopilotBridgePeer(t, harness.projectBinary(projectPath), projectPath, "33333333-3333-4333-8333-333333333333")
	defer peer.close(t)
	member := peer.onboard(t)
	channel := blackboxChannelID(t, harness, projectPath, "global")
	if frame := peer.request(t, "session.signal", map[string]any{"kind": "idle"}); frame.Error != nil {
		t.Fatalf("session.signal idle: %+v", frame.Error)
	}
	send := func(body string) {
		t.Helper()
		harness.mustRun(t, projectPath, "chat", "send", "--channel", channel, "--to", member, "--text", body, "--json")
	}
	land := func() (string, string) {
		t.Helper()
		deadline := time.Now().Add(45 * time.Second)
		for time.Now().Before(deadline) {
			frame := peer.read(t)
			if prompt, ok := copilotLandingPrompt(t, frame); ok {
				var payload struct {
					BatchID string `json:"batch_id"`
				}
				_ = json.Unmarshal(frame.Payload, &payload)
				return prompt, payload.BatchID
			}
		}
		t.Fatal("no mail.land within 45s")
		return "", ""
	}
	accept := func(batch string) {
		t.Helper()
		result, _ := json.Marshal(map[string]any{"version": 2, "kind": "event", "method": "mail.land_result", "payload": map[string]string{"batch_id": batch, "outcome": "accepted"}})
		if _, err := fmt.Fprintf(peer.stdin, "%s\n", result); err != nil {
			t.Fatal(err)
		}
	}
	body := func(tag string, i int) string {
		b := fmt.Sprintf("%s-%02d-", tag, i)
		return b + strings.Repeat("p", 16000-len(b))
	}

	for i := 0; i < 10; i++ {
		send(body("lw-cp", i))
	}
	prompt, batch := land()
	for i := 0; i < 10; i++ {
		if !strings.Contains(prompt, body("lw-cp", i)) {
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: message %d of the ten is shown whole", i)
		}
	}
	if strings.Contains(prompt, "Read the rest with the message tool") || strings.Contains(prompt, "earlier message") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: nothing is cut or counted when ten fit the route: %.300q", prompt)
	}
	accept(batch)
	time.Sleep(2 * time.Second)
	peer.request(t, "session.signal", map[string]any{"kind": "idle"})

	for i := 0; i < 20; i++ {
		send(body("lw-cq", i))
	}
	prompt, batch = land()
	if len(prompt) > 196608 {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the landing is %d bytes, over the route's 196 608-byte capacity", len(prompt))
	}
	shown := 0
	for i := 19; i >= 0; i-- {
		switch {
		case strings.Contains(prompt, body("lw-cq", i)):
			if shown != 19-i {
				t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the shown messages are the newest, without a gap (message %d)", i)
			}
			shown++
		case strings.Contains(prompt, fmt.Sprintf("lw-cq-%02d-", i)):
			t.Errorf("LANDWHOLE_PRODUCT_FAILURE: message %d is cut, not whole", i)
		}
	}
	if shown < 11 || shown > 12 {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: 196 608 bytes hold 12 messages of 16 000 bytes less the header, got %d shown", shown)
	}
	if want := fmt.Sprintf("%d earlier messages are waiting. Read them with the inbox tool.", 20-shown); !strings.Contains(prompt, want) {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the rest is counted (%q): %.300q", want, prompt)
	}
	logs, _ := os.ReadFile(filepath.Join(projectPath, ".teamup", "logs", "connectors", member+".log"))
	if strings.Contains(string(logs)+peer.stderr.String(), "accepts at most") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the split diagnostic no longer exists: %s", logs)
	}

	// A-1, Copilot: a 200 000-byte message does not fit 196 608 bytes and is a
	// count, never cut.
	accept(batch)
	time.Sleep(2 * time.Second)
	peer.request(t, "session.signal", map[string]any{"kind": "idle"})
	big := "lw-bigcp-" + strings.Repeat("g", 200000-len("lw-bigcp-"))
	landwholeSendAPI(t, harness, projectPath, channel, member, big) // over the CLI's 64 KiB --text bound
	prompt, _ = land()
	if strings.Contains(prompt, "lw-bigcp-") || len(prompt) > 196608 {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: a 200 000-byte message is counted, not shown or cut: %d bytes", len(prompt))
	}
	if !strings.Contains(prompt, "1 new message is waiting.") {
		t.Errorf("LANDWHOLE_PRODUCT_FAILURE: the landing counts the message: %.300q", prompt)
	}
}

// landwholeSendAPI sends a normal message as the operator through POST
// /v1/messages, for texts over the CLI's 64 KiB --text bound.
func landwholeSendAPI(t *testing.T, harness *runtimeHarness, projectPath, channel, member, text string) string {
	t.Helper()
	api := newExternalAPIClient(externalStatus(t, harness, projectPath).SocketPath)
	code, data := api.request(t, "POST", "/v1/sessions/operator", fmt.Sprintf(`{"attach_human":true,"connector_protocol":%d}`, connectorprotocol.Current()), "", nil)
	var session struct {
		Handle string `json:"session_handle"`
	}
	if code != 201 || json.Unmarshal(data, &session) != nil || session.Handle == "" {
		t.Fatalf("fixture precondition: operator session: %d %.300s", code, data)
	}
	body, _ := json.Marshal(map[string]any{"channel_id": channel, "recipient_member_ids": []string{member}, "priority": "normal",
		"content": map[string]any{"format": "text/plain", "text": text}})
	code, data = api.request(t, "POST", "/v1/messages", string(body), session.Handle, map[string]string{"Idempotency-Key": fmt.Sprintf("lw-api-%d", time.Now().UnixNano())})
	var sent struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if code != 201 || json.Unmarshal(data, &sent) != nil || sent.Message.ID == "" {
		t.Fatalf("fixture precondition: API send: %d %.300s", code, data)
	}
	return sent.Message.ID
}
