//go:build acceptance && workerhost

package followup

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// B12 and B13: a managed worker's connector attaches by its subject, and its
// start (connector.md §1 "A managed connector's start", host.md §8).

const p6Namespace = "claude-code-session-v1"

// rebindWorker gives a created worker its real subject through the host's
// worker report and returns the subject value.
func (r *p6Room) rebindWorker(c p6Created, value string) {
	r.f.t.Helper()
	rep := r.host.call(http.MethodPut, "/v1/hosts/self/workers/"+c.MemberID, map[string]any{
		"adapter": "claude-stream-json", "state": "starting", "sub_state": nil, "reason": nil, "model": p6Model, "effort": "medium",
		"context": nil, "quota": []any{}, "recovering_since": nil, "autocompact": "auto",
		"rebind": map[string]any{"command_id": c.Command.CommandID, "subject": map[string]any{"namespace": p6Namespace, "value": value}},
	})
	if rep.Status != http.StatusNoContent {
		r.f.t.Fatalf("worker report with the create's rebind = %d %s, want 204", rep.Status, rep.Body)
	}
}

func managedAttachBody(value string) map[string]any {
	return protocolField(map[string]any{
		"adapter_id": "claude-stream-json", "adapter_version": "1", "subject_namespace": p6Namespace, "subject_value": value,
		"display_name": "managed attach",
	})
}

// B12 (interface file /v1/sessions/agent, D-R17): the managed member attaches
// by its subject with no managed_owner; an unknown subject is not_enrolled; a
// dismissed worker is 403 `This agent was removed from the room.`; an older
// Client is teamup_updated; a body still carrying managed_owner is 400.
func TestWorkerHostManagedAttachBySubject(t *testing.T) {
	r := newP6Room(t)
	c := r.create("b12-worker")
	const value = "123e4567-e89b-12d3-a456-4266141740e6"
	r.rebindWorker(c, value)
	res := r.f.do(http.MethodPost, "/v1/sessions/agent", "", managedAttachBody(value))
	if res.Status >= 300 {
		t.Errorf("the managed member attaches by its subject (no join, no managed_owner): %d %s", res.Status, res.Body)
	}
	expectRefusal(t, "an unknown subject", r.f.do(http.MethodPost, "/v1/sessions/agent", "", managedAttachBody("123e4567-e89b-12d3-a456-426614174fff")), http.StatusConflict, "not_enrolled", "")
	old := managedAttachBody(value)
	old["connector_protocol"] = 0
	expectRefusal(t, "an older client", r.f.do(http.MethodPost, "/v1/sessions/agent", "", old), http.StatusConflict, "teamup_updated", "")
	owner := managedAttachBody(value)
	owner["managed_owner"] = map[string]any{"binding_id": "bnd_x"}
	expectRefusal(t, "a body still carrying managed_owner", r.f.do(http.MethodPost, "/v1/sessions/agent", "", owner), http.StatusBadRequest, "invalid_request", "")
	var member struct {
		Revision int `json:"revision"`
	}
	r.f.do(http.MethodGet, "/v1/members/"+c.MemberID, r.owner, nil).decode(t, &member)
	if d := r.f.do(http.MethodPost, "/v1/members/"+c.MemberID+":dismiss", r.owner, map[string]any{"expected_revision": member.Revision, "confirm": true, "idempotency_key": "p6-b12-dismiss", "options": map[string]any{"delete_native_session": false}}); d.Status != http.StatusOK {
		t.Fatalf("fixture precondition: dismiss = %d %s", d.Status, d.Body)
	}
	expectRefusal(t, "a dismissed worker's subject", r.f.do(http.MethodPost, "/v1/sessions/agent", "", managedAttachBody(value)), http.StatusForbidden, "forbidden", "This agent was removed from the room.")
}

// managedEnv is the four managed variables, with one left out when skip names it.
func managedEnv(link, member, nonce, subject, skip string) []string {
	var out []string
	for k, v := range map[string]string{"TEAMUP_MANAGED_LINK": link, "TEAMUP_MANAGED_MEMBER": member, "TEAMUP_MANAGED_NONCE": nonce, "TEAMUP_MANAGED_SUBJECT": subject} {
		if k != skip {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// B13a (connector.md §1): a managed start missing any variable exits 2 with
// `Managed start is missing <variable>.` on stderr.
func TestWorkerHostManagedStartMissingVariable(t *testing.T) {
	f := newFixture(t)
	f.up()
	for _, missing := range []string{"TEAMUP_MANAGED_LINK", "TEAMUP_MANAGED_MEMBER", "TEAMUP_MANAGED_NONCE", "TEAMUP_MANAGED_SUBJECT"} {
		ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
		cmd := exec.CommandContext(ctx, f.executable(), "connector", "claude", "mcp", "--managed", "--project", f.project)
		cmd.Dir = f.project
		cmd.Env = append(append([]string{}, f.env...), managedEnv(filepath.Join(f.root, "link.sock"), "mem_00000000000000000000000000", strings.Repeat("ab", 32), p6Namespace+":123e4567-e89b-12d3-a456-4266141740e7", missing)...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		err := cmd.Run()
		cancel()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		}
		if code != 2 || !strings.Contains(stderr.String(), "Managed start is missing "+missing+".") {
			t.Errorf("managed start without %s: want exit 2 and `Managed start is missing %s.` on stderr, got exit %d (%v):\n%s", missing, missing, code, err, stderr.String())
		}
	}
}

// fakeLink is the host's managed link, played by the test.
type fakeLink struct {
	path   string
	frames chan map[string]any
	answer string // the reply to hello: "welcome" or "refused"
}

func (f *fixture) newFakeLink(answer string) *fakeLink {
	f.t.Helper()
	// The connector refuses a link socket with group or other bits
	// (host.md §8, mode 0600), so the fake one lives in a private directory
	// and is 0600 whatever the umask.
	dir := filepath.Join(f.root, "hl")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	l := &fakeLink{path: filepath.Join(dir, "hl.sock"), frames: make(chan map[string]any, 16), answer: answer}
	listener, err := net.Listen("unix", l.path)
	if err != nil {
		f.t.Fatalf("fixture precondition: listen on the fake link: %v", err)
	}
	if err := os.Chmod(l.path, 0o600); err != nil {
		f.t.Fatalf("fixture precondition: chmod the fake link: %v", err)
	}
	f.t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go l.serve(conn)
		}
	}()
	return l
}

func (l *fakeLink) serve(conn net.Conn) {
	{
		defer conn.Close()
		scanner := bufio.NewScanner(conn)
		scanner.Buffer(make([]byte, 1<<16), 1<<20)
		for scanner.Scan() {
			var frame map[string]any
			if json.Unmarshal(scanner.Bytes(), &frame) != nil {
				return
			}
			l.frames <- frame
			if frame["type"] == "hello" {
				reply := `{"type":"welcome","protocol":1}`
				if l.answer == "refused" {
					reply = `{"type":"refused","reason":"stale_launch"}`
				}
				_, _ = conn.Write([]byte(reply + "\n"))
				if l.answer == "refused" {
					return
				}
			}
		}
	}
}

// next returns the next hello/joined frame; `status` frames, which the
// connector may send on any room-connection change (host.md §8), are skipped.
func (l *fakeLink) next(t *testing.T, within time.Duration) map[string]any {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case frame := <-l.frames:
			if frame["type"] == "status" {
				continue
			}
			return frame
		case <-deadline:
			t.Fatalf("no frame on the managed link within %s", within)
			return nil
		}
	}
}

// B13b (connector.md §1, host.md §8): with all four variables, before any tool
// call the connector sends hello, attaches with TEAMUP_MANAGED_SUBJECT, then
// Sends joined; it offers no join tool.
func TestWorkerHostManagedStartAttachesBeforeAnyToolCall(t *testing.T) {
	r := newP6Room(t)
	c := r.create("b13-worker")
	const value = "123e4567-e89b-12d3-a456-4266141740e8"
	r.rebindWorker(c, value)
	link := r.f.newFakeLink("welcome")
	nonce := strings.Repeat("cd", 32)
	cmd := exec.Command(r.f.executable(), "connector", "claude", "mcp", "--managed", "--project", r.f.project)
	cmd.Dir = r.f.project
	cmd.Env = append(append([]string{}, r.f.env...), managedEnv(link.path, c.MemberID, nonce, p6Namespace+":"+value, "")...)
	client := mcp.NewClient(&mcp.Implementation{Name: "p6-b13", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("the managed connector's MCP start: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	hello := link.next(t, 10*time.Second)
	if hello["type"] != "hello" || hello["member_id"] != c.MemberID || hello["launch_nonce"] != nonce || hello["protocol"] != float64(1) {
		t.Fatalf("the first link frame is hello {protocol 1, member_id, launch_nonce}: %v", hello)
	}
	joined := link.next(t, 15*time.Second)
	if joined["type"] != "joined" {
		t.Fatalf("after its attach the connector sends joined, without any tool call: %v", joined)
	}
	online := false
	for _, m := range r.f.members(r.owner) {
		if m.ID == c.MemberID && m.Presence == "online" {
			online = true
		}
	}
	if !online {
		t.Errorf("the managed member is attached (online) once joined is sent")
	}
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "join" {
			t.Errorf("a managed connector never offers the join tool")
		}
	}
}

// B13c (host.md §8, connector.md §1): a refused hello makes the connector
// Exit without attaching.
func TestWorkerHostManagedStartRefusedExits(t *testing.T) {
	r := newP6Room(t)
	c := r.create("b13c-worker")
	const value = "123e4567-e89b-12d3-a456-4266141740e9"
	r.rebindWorker(c, value)
	link := r.f.newFakeLink("refused")
	cmd := exec.Command(r.f.executable(), "connector", "claude", "mcp", "--managed", "--project", r.f.project)
	cmd.Dir = r.f.project
	cmd.Env = append(append([]string{}, r.f.env...), managedEnv(link.path, c.MemberID, strings.Repeat("ef", 32), p6Namespace+":"+value, "")...)
	stdin, _ := cmd.StdinPipe()
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	if hello := link.next(t, 10*time.Second); hello["type"] != "hello" {
		t.Fatalf("the first link frame is hello: %v", hello)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("a refused hello must make the connector exit")
	}
	for _, m := range r.f.members(r.owner) {
		if m.ID == c.MemberID && m.Presence == "online" {
			t.Errorf("a refused connector must not attach")
		}
	}
	_ = os.Remove(link.path)
}

// B13d (connector.md §1, D-R17; the property kept from the withdrawn
// TestManagedClaudeConnectorWakeUpBlackBox): a managed connector that is
// killed and started again with the same launch attaches the same member by
// its subject (hello, joined again); the room still has one member for that
// Conversation.
func TestWorkerHostManagedRestartKeepsOneMember(t *testing.T) {
	r := newP6Room(t)
	c := r.create("b13d-worker")
	const value = "123e4567-e89b-12d3-a456-4266141740ea"
	r.rebindWorker(c, value)
	link := r.f.newFakeLink("welcome")
	nonce := strings.Repeat("ab", 32)
	start := func() *exec.Cmd {
		cmd := exec.Command(r.f.executable(), "connector", "claude", "mcp", "--managed", "--project", r.f.project)
		cmd.Dir = r.f.project
		cmd.Env = append(append([]string{}, r.f.env...), managedEnv(link.path, c.MemberID, nonce, p6Namespace+":"+value, "")...)
		stdin, _ := cmd.StdinPipe()
		t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	first := start()
	for _, want := range []string{"hello", "joined"} {
		if frame := link.next(t, 15*time.Second); frame["type"] != want {
			t.Fatalf("first start: want %s, got %v", want, frame)
		}
	}
	agents := r.countAgents()
	_ = first.Process.Kill()
	_ = first.Wait()
	start()
	for _, want := range []string{"hello", "joined"} {
		if frame := link.next(t, 15*time.Second); frame["type"] != want {
			t.Fatalf("after the restart: want %s again, got %v", want, frame)
		}
	}
	if n := r.countAgents(); n != agents {
		t.Errorf("a restarted managed connector reattaches the same member; agents %d -> %d", agents, n)
	}
	online := false
	for _, m := range r.f.members(r.owner) {
		if m.ID == c.MemberID && m.Presence == "online" {
			online = true
		}
	}
	if !online {
		t.Errorf("the same member is attached again after the restart")
	}
}
