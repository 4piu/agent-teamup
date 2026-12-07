//go:build acceptance && workerhost

package followup

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// the maintained real-room builder, real host and real connector.
// Only agy is fake. This test never launches a browser or a native/model app.
func TestManagedAntigravityToolReply(t *testing.T) {
	f := newFixture(t)
	evidence := os.Getenv("ANTIGRAVITY_EVIDENCE")
	if evidence == "" {
		t.Fatal("ANTIGRAVITY_EVIDENCE must name the external evidence directory")
	}
	fakeDir := filepath.Join(f.root, "fake-agy")
	if err := os.MkdirAll(fakeDir, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(f.repoRoot(), "acceptance/antigravity/fake-agy.py"))
	if err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(fakeDir, "agy")
	if err := os.WriteFile(fake, raw, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for name, source := range map[string]string{
			"fake-events.jsonl":     filepath.Join(fakeDir, "fake-events.jsonl"),
			"server.log":            filepath.Join(f.teamup(), "logs/server.log"),
			"session-manager.trace": filepath.Join(f.teamup(), "logs/plugins/teamup.session-manager.trace"),
		} {
			if data, err := os.ReadFile(source); err == nil {
				if err := os.WriteFile(filepath.Join(evidence, name), data, 0600); err != nil {
					t.Error(err)
				}
			}
		}
	})
	f.installSessionManager()
	section, _ := json.Marshal(map[string]any{"antigravity_binary": fake, "claude_binary": "/bin/false", "codex_binary": "/bin/false", "copilot_binary": "/bin/false", "opencode_binary": "/bin/false"})
	f.writeCfg("plugins/"+sessionManagerID+".json", string(section))
	templates, _ := json.Marshal(map[string]any{"antigravity": map[string]any{"adapter": "antigravity-acp", "sandbox": "danger-full-access", "model": "gemini-3.8-flash-low"}})
	f.writeCfg("templates.json", string(templates))
	f.up()
	f.must("plugin", "enable", sessionManagerID, "--json")
	owner := f.operator()
	var hosts struct {
		Hosts []struct {
			HostID string `json:"host_id"`
			Report struct {
				Adapters []struct {
					Adapter   string `json:"adapter"`
					Available bool   `json:"available"`
				} `json:"adapters"`
			} `json:"report"`
		} `json:"hosts"`
	}
	host := ""
	f.waitFor(30*time.Second, func() bool {
		f.do(http.MethodGet, "/v1/hosts", owner, nil).decode(t, &hosts)
		for _, h := range hosts.Hosts {
			for _, a := range h.Report.Adapters {
				if a.Adapter == "antigravity-acp" && a.Available {
					host = h.HostID
					return true
				}
			}
		}
		return false
	}, "ANTIGRAVITY_PRODUCT_FAILURE: main must offer the managed Antigravity adapter")
	h := &managedRealHost{f: f, owner: owner, hostID: host}
	var cfg struct {
		Revision string `json:"revision"`
	}
	f.do(http.MethodGet, "/v1/config", owner, nil).decode(t, &cfg)
	delay := f.do(http.MethodPut, "/v1/config/settings", owner, map[string]any{"expected_revision": cfg.Revision, "values": map[string]any{"normal_delay_ms": 0}})
	if delay.Status != http.StatusOK {
		t.Fatalf("scratch delay setup: %d %s", delay.Status, delay.Body)
	}
	response := f.do(http.MethodPost, "/v1/workers", owner, map[string]any{"kind": "create", "idempotency_key": "antigravity-create", "args": map[string]any{"host": host, "template": "antigravity", "folder": f.project, "model": "gemini-3.8-flash-low", "effort": nil, "autocompact": "auto", "display_name": "Antigravity fake worker", "description": "Antigravity worker launch"}})
	if response.Status != http.StatusCreated {
		t.Fatalf("ANTIGRAVITY_PRODUCT_FAILURE: create = %d %s", response.Status, response.Body)
	}
	var created managedCreated
	response.decode(t, &created)
	command := h.waitCommand(created.MemberID, created.Command.CommandID, 60*time.Second)
	if command.State != "done" {
		t.Fatalf("ANTIGRAVITY_PRODUCT_FAILURE: create command: %+v", command)
	}
	idle := func() bool {
		var doc struct {
			Worker *struct {
				State    string `json:"state"`
				SubState string `json:"sub_state"`
			} `json:"worker"`
		}
		f.do(http.MethodGet, "/v1/members/"+created.MemberID, owner, nil).decode(t, &doc)
		return doc.Worker != nil && doc.Worker.State == "running" && doc.Worker.SubState == "idle"
	}
	f.waitFor(30*time.Second, idle, "Antigravity running idle")
	channel := f.channelID(owner)
	members := f.members(owner)
	person := ""
	for _, member := range members {
		if member.Kind == "human" {
			person = member.ID
		}
	}
	if person == "" {
		t.Fatal("scratch human session must have a member")
	}
	marker := "ANTIGRAVITY_FAKE_TOOL_REPLY"
	f.post(f.sender(), channel, created.MemberID, fmt.Sprintf("ANTIGRAVITY_REPLY channel=%s recipient=%s marker=%s", channel, person, marker), nil)
	f.waitFor(45*time.Second, func() bool {
		var page struct {
			Messages []struct {
				Sender  string `json:"sender_member_id"`
				Content struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"messages"`
		}
		result := f.do(http.MethodGet, "/v1/messages?sender_member_id="+created.MemberID+"&limit=100", owner, nil)
		if result.Status != http.StatusOK {
			t.Fatalf("messages = %d %s", result.Status, result.Body)
		}
		result.decode(t, &page)
		for _, message := range page.Messages {
			if message.Sender == created.MemberID && message.Content.Text == marker {
				return true
			}
		}
		return false
	}, "actual managed connector send reply in the room")
	f.waitFor(30*time.Second, idle, "Antigravity returns running idle")
	events, err := os.ReadFile(filepath.Join(fakeDir, "fake-events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	discovery, firstTurn := float64(0), float64(0)
	var tools []string
	for _, line := range strings.Split(strings.TrimSpace(string(events)), "\n") {
		var event struct {
			Event string  `json:"event"`
			At    float64 `json:"at"`
			Name  string  `json:"name"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event.Event == "tools_list_complete" && discovery == 0 {
			discovery = event.At
		}
		if event.Event == "prompt_started" && firstTurn == 0 {
			firstTurn = event.At
		}
		if event.Event == "tool_completed" {
			tools = append(tools, event.Name)
		}
	}
	if discovery == 0 || firstTurn < discovery {
		t.Fatalf("delivery must follow actual tools/list: discovery=%f prompt=%f", discovery, firstTurn)
	}
	if strings.Join(tools, ",") != "status,send" {
		t.Fatalf("actual completed MCP tools = %v", tools)
	}
	trace, err := os.ReadFile(filepath.Join(f.teamup(), "logs/plugins/teamup.session-manager.trace"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(trace), "Antigravity asked to run a tool; Teamup allowed it once.") {
		t.Fatal("ANTIGRAVITY_PRODUCT_FAILURE: missing allowed permission trace")
	}
	// Supplement the real native cancelled response with an explicit room-side
	// receipt check, without spending another model task.
	mail := f.post(f.sender(), channel, created.MemberID, "ANTIGRAVITY_CANCELLABLE", nil)
	f.waitFor(15*time.Second, func() bool {
		raw, _ := os.ReadFile(filepath.Join(fakeDir, "fake-events.jsonl"))
		return strings.Count(string(raw), `"event": "prompt_started"`) == 2
	}, "second fake native task started")
	h.waitState(created.MemberID, "running", 10*time.Second)
	stop := f.do(http.MethodPost, "/v1/workers/"+created.MemberID+"/commands", owner, map[string]any{"kind": "stop_task", "args": map[string]any{}, "idempotency_key": "antigravity-receipt-stop"})
	if stop.Status != 201 {
		t.Fatalf("Stop task: %d %s", stop.Status, stop.Body)
	}
	var admitted managedCommand
	stop.decode(t, &admitted)
	settled := h.waitCommand(created.MemberID, admitted.CommandID, 15*time.Second)
	if settled.State != "done" {
		t.Fatalf("Stop task state %s", settled.State)
	}
	f.waitFor(15*time.Second, idle, "cancelled fake task returns idle")
	f.waitFor(10*time.Second, func() bool { return landSeen(f, mail.ID, created.MemberID) }, "cancelled task mail remains delivered and Seen")
	proof := f.do(http.MethodGet, "/v1/messages/"+mail.ID, owner, nil)
	_ = os.WriteFile(filepath.Join(evidence, "delivered-receipt.json"), proof.Body, 0600)

}
