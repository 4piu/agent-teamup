//go:build acceptance && workerhost

package followup

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// add existing makes the member with the
// conversation's real subject at admission (its connector attaches by that
// subject before any report), and the worker has no state until the host's
// First report.
func TestWorkerHostAddExistingRealSubject(t *testing.T) {
	r := newManagedHostFixture(t)
	const conv = "123e4567-e89b-12d3-a456-4266141740f1"
	r.host.report(conv)
	res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "add_existing", "idempotency_key": "add-owner-run-worker", "args": map[string]any{
		"host": r.host.serviceID, "template": "claude-worker", "adapter": "claude-stream-json", "conversation": conv, "display_name": "adopt-worker", "description": "", "autocompact": "auto",
	}})
	if res.Status != http.StatusCreated {
		t.Fatalf("add_existing = %d %s, want 201", res.Status, res.Body)
	}
	var c managedCreated
	res.decode(t, &c)
	var doc map[string]json.RawMessage
	r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil).decode(t, &doc)
	if string(doc["worker"]) != "null" {
		t.Errorf("no state is chosen at admission; the worker is null until the first report: %s", doc["worker"])
	}
	if att := r.f.do(http.MethodPost, "/v1/sessions/agent", "", managedAttachBody(conv)); att.Status >= 300 {
		t.Errorf("the member's identity is the conversation's real subject from admission (attach by it): %d %s", att.Status, att.Body)
	}
}

// and PM-A : a
// create or add_existing that ends failed or refused dismisses its member in
// the same transaction: kind system with that command's ID, gone from member
// lists, with its name available again. The host's failed Adopt carries
// `The conversation <id> can't be opened.`
func TestWorkerHostFailedOrRefusedAdmissionDismisses(t *testing.T) {
	r := newManagedHostFixture(t)
	ends := func(t *testing.T, c managedCreated, outcome, text string) {
		t.Helper()
		if !has(r.host, c.Command.CommandID) {
			t.Fatalf("fixture precondition: the host fetches %s", c.Command.CommandID)
		}
		if res := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+c.Command.CommandID+":result", map[string]any{"outcome": outcome, "text": text}); res.Status != http.StatusNoContent {
			t.Fatalf("host %s result = %d %s", outcome, res.Status, res.Body)
		}
		var cmd managedCommand
		r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands/"+c.Command.CommandID, r.owner, nil).decode(t, &cmd)
		if cmd.State != outcome || cmd.ResultText == nil || *cmd.ResultText != text {
			t.Errorf("the command ends %s with %q: %s %v", outcome, text, cmd.State, cmd.ResultText)
		}
		for _, m := range r.f.members(r.owner) {
			if m.ID == c.MemberID {
				t.Errorf("a %s %s dismisses the member: it is still listed", outcome, c.Command.Kind)
			}
		}
		doc := r.f.do(http.MethodGet, "/v1/members/"+c.MemberID+"/dismissal", r.owner, nil)
		var d struct {
			Kind      string  `json:"kind"`
			CommandID *string `json:"command_id"`
		}
		if doc.Status != http.StatusOK || json.Unmarshal(doc.Body, &d) != nil || d.Kind != "system" || d.CommandID == nil || *d.CommandID != c.Command.CommandID {
			t.Errorf("the dismissal is kind system with the command's ID %s: %d %s", c.Command.CommandID, doc.Status, doc.Body)
		}
	}
	t.Run("add_existing failed", func(t *testing.T) {
		const conv = "123e4567-e89b-12d3-a456-4266141740b6"
		r.host.report(conv)
		res := r.f.do(http.MethodPost, "/v1/workers", r.owner, map[string]any{"kind": "add_existing", "idempotency_key": "add-managed-worker", "args": map[string]any{
			"host": r.host.serviceID, "template": "claude-worker", "adapter": "claude-stream-json", "conversation": conv, "display_name": "reuse-added", "description": "", "autocompact": "auto",
		}})
		if res.Status != http.StatusCreated {
			t.Fatalf("add_existing = %d %s, want 201", res.Status, res.Body)
		}
		var c managedCreated
		res.decode(t, &c)
		ends(t, c, "failed", "The conversation "+conv+" can't be opened.")
	})
	t.Run("create refused", func(t *testing.T) {
		c := r.create("reuse-created")
		ends(t, c, "refused", "The worker can't be created here.")
		if again := r.f.do(http.MethodPost, "/v1/workers", r.owner, createBody(r.host.serviceID, "claude-worker", "reuse-created")); again.Status != http.StatusCreated {
			t.Errorf("the dismissed member's name is free again: %d %s", again.Status, again.Body)
		}
	})
}

// a create admitted while the host's session is live
// fails at once when that session ends before the host fetches it, with
// `The host went offline before the worker was created.`; the member is
// system-dismissed (not listed, name free again); a create admitted under
// The host's later session stays pending and reaches the host.
func TestWorkerHostHostSessionEndsBeforeFetch(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("recreate-worker")
	r.f.must("plugin", "disable", r.host.pluginID, "--json")
	r.f.waitFor(actionTimeout, func() bool {
		var cmd managedCommand
		r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands/"+c.Command.CommandID, r.owner, nil).decode(t, &cmd)
		return cmd.State != "pending"
	}, "the unfetched create to finish once the host's session ended")
	var cmd managedCommand
	r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands/"+c.Command.CommandID, r.owner, nil).decode(t, &cmd)
	if cmd.State != "failed" || cmd.ResultText == nil || *cmd.ResultText != "The host went offline before the worker was created." {
		t.Errorf("want failed `The host went offline before the worker was created.`, got %s %v", cmd.State, cmd.ResultText)
	}
	for _, m := range r.f.members(r.owner) {
		if m.ID == c.MemberID {
			t.Errorf("a system-dismissed member never appears in member lists")
		}
	}
	r.f.must("plugin", "enable", r.host.pluginID, "--json")
	r.f.waitFor(actionTimeout, func() bool { return r.host.report().Status == http.StatusNoContent }, "the host's later session to report")
	again := r.create("recreate-worker") // the name is free again
	if again.Command.State != "pending" {
		t.Errorf("a create under the later session stays pending: %+v", again.Command)
	}
	if !has(r.host, again.Command.CommandID) {
		t.Errorf("the create admitted under the later session reaches the host")
	}
}

// the host fetched a change_model and its session ends:
// the command is unknown with `The host went offline during this command.`;
// The host's result once it is back replaces unknown.
func TestWorkerHostHostDropsMidCommand(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("temporary-worker")
	r.completeCreate(c)
	r.reportRunning(r.host, c.MemberID)
	var change managedCommand
	r.command(c.MemberID, "change_model", map[string]any{"model": managedModel, "effort": "high"}).decode(t, &change)
	if !has(r.host, change.CommandID) {
		t.Fatalf("fixture precondition: the host fetches the change_model")
	}
	r.f.must("plugin", "disable", r.host.pluginID, "--json")
	read := func() managedCommand {
		var cmd managedCommand
		r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands/"+change.CommandID, r.owner, nil).decode(t, &cmd)
		return cmd
	}
	r.f.waitFor(actionTimeout, func() bool { return read().State == "unknown" }, "the dispatched command to become unknown")
	if got := read(); got.ResultText == nil || *got.ResultText != "The host went offline during this command." {
		t.Errorf("unknown carries `The host went offline during this command.`: %v", got.ResultText)
	}
	r.f.must("plugin", "enable", r.host.pluginID, "--json")
	r.f.waitFor(actionTimeout, func() bool { return r.host.report().Status == http.StatusNoContent }, "the host back")
	res := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+change.CommandID+":result", map[string]any{"outcome": "done", "text": ""})
	if res.Status != http.StatusNoContent || read().State != "done" {
		t.Errorf("the host's result once back replaces unknown: %d %s, state %s", res.Status, res.Body, read().State)
	}
}

// A host refusal is recorded in history as refused with its text,
// Not as failed and not omitted.
func TestWorkerHostRefusalRecorded(t *testing.T) {
	r := newManagedHostFixture(t)
	c := r.create("launch-worker")
	r.reportRunning(r.host, c.MemberID)
	var clear managedCommand
	r.command(c.MemberID, "clear", nil).decode(t, &clear)
	if res := r.host.call(http.MethodPost, "/v1/hosts/self/commands/"+clear.CommandID+":result", map[string]any{"outcome": "refused", "text": "The worker is busy."}); res.Status != http.StatusNoContent {
		t.Fatalf("refused result = %d %s", res.Status, res.Body)
	}
	var page struct {
		Items []managedCommand `json:"items"`
	}
	r.f.do(http.MethodGet, "/v1/workers/"+c.MemberID+"/commands", r.owner, nil).decode(t, &page)
	for _, cmd := range page.Items {
		if cmd.CommandID == clear.CommandID {
			if cmd.State != "refused" || cmd.ResultText == nil || *cmd.ResultText != "The worker is busy." {
				t.Errorf("the refusal is recorded as refused with its text: %+v", cmd)
			}
			return
		}
	}
	t.Errorf("the refused command is missing from history")
}

// Connecting and dropping a host appends host.updated, a
// payload-free hint {resource_type host, resource_id <host_id>}, on members'
// Streams and not on services' streams.
func TestWorkerHostHostEvents(t *testing.T) {
	f := newFixture(t)
	f.up()
	owner := f.operator()
	after := f.through(owner)
	live := f.openLedger(owner, after)
	defer live.stop()
	h := f.installFakeHost("fu.host", "Fixture Host", "claude-stream-json")
	f.waitFor(actionTimeout, func() bool {
		return strings.Contains(live.text(), "host.updated") && strings.Contains(live.text(), h.serviceID)
	}, "host.updated for the connected host on a member's stream")
	text := live.text()
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "host.updated") && !strings.Contains(line, `"resource_type":"host"`) {
			t.Errorf("host.updated names resource_type host: %s", line)
		}
	}
	// services: the fake host reads its own stream for 1.5 s
	name := "read-worker-events"
	cmd, _ := json.Marshal(map[string]any{"name": name, "kind": "events", "count": 1500})
	_ = os.WriteFile(filepath.Join(h.dir, "cmd", name+".json"), cmd, 0o600)
	var out struct {
		Frames string `json:"frames"`
	}
	f.waitFor(actionTimeout, func() bool {
		data, err := os.ReadFile(filepath.Join(h.dir, "out", name+".json"))
		return err == nil && json.Unmarshal(data, &out) == nil
	}, "the service's own stream sample")
	if strings.Contains(out.Frames, "host.updated") {
		t.Errorf("host.updated must not reach a service's stream")
	}
}

// An agent's worker tools are exactly
// Hosts, worker_create, worker_command and worker_history.
func TestWorkerHostWorkerTools(t *testing.T) {
	f := newFixture(t)
	f.up()
	cmd := exec.Command(f.executable(), "connector", "claude", "mcp")
	cmd.Dir = f.project
	cmd.Env = append(append([]string{}, f.env...), "CLAUDE_CODE_SESSION_ID=123e4567-e89b-12d3-a456-4266141740f2",
		"CLAUDE_PROJECT_DIR="+f.project, "TEAMUP_EXPECTED_ROOM_ID="+f.projectID())
	client := mcp.NewClient(&mcp.Implementation{Name: "worker-exit", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("fixture precondition: connector MCP start: %v", err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	var worker []string
	for _, tool := range tools.Tools {
		if tool.Name == "hosts" || strings.HasPrefix(tool.Name, "worker") {
			worker = append(worker, tool.Name)
		}
	}
	if strings.Join(sorted(worker), ",") != "hosts,worker_command,worker_create,worker_history" {
		t.Errorf("the worker tools are exactly hosts, worker_create, worker_command, worker_history; got %v", sorted(worker))
	}
}
