//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
)

// holdProcess drives a real `connector <amp|pi> hold` child the way its
// plugin does.
type holdProcess struct {
	t      *testing.T
	stdin  io.WriteCloser
	frames chan map[string]any
	exited chan struct{} // closed once the child has been reaped
	serial int
}

func startHold(t *testing.T, harness *runtimeHarness, projectPath string, arguments ...string) (*holdProcess, map[string]any) {
	t.Helper()
	command := harness.command(projectPath, nil, append([]string{"connector"}, arguments...)...)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	hold := &holdProcess{t: t, stdin: stdin, frames: make(chan map[string]any, 16), exited: make(chan struct{})}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), 2<<20)
		for scanner.Scan() {
			var frame map[string]any
			if json.Unmarshal(scanner.Bytes(), &frame) == nil {
				hold.frames <- frame
			}
		}
		close(hold.frames)
	}()
	go func() { _ = command.Wait(); close(hold.exited) }()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case <-hold.exited:
		case <-time.After(15 * time.Second):
			_ = command.Process.Kill()
		}
	})
	var subject string
	for i, argument := range arguments {
		if (argument == "--thread-id" || argument == "--session-id") && i+1 < len(arguments) {
			subject = arguments[i+1]
		}
	}
	hello, _ := json.Marshal(map[string]any{"kind": "hello", "native_subject": subject, "child_generation": 1})
	if _, err := stdin.Write(append(hello, '\n')); err != nil {
		t.Fatal(err)
	}
	return hold, hold.next()
}

func (hold *holdProcess) next() map[string]any {
	hold.t.Helper()
	select {
	case frame, ok := <-hold.frames:
		if !ok {
			hold.t.Fatal("hold closed its output")
		}
		return frame
	case <-time.After(30 * time.Second):
		hold.t.Fatal("hold did not answer")
		return nil
	}
}

func (hold *holdProcess) tool(method, input string) (map[string]any, string) {
	result, message := hold.toolResult(method, input)
	if message != "" {
		return nil, message
	}
	// All model-facing results, including join, are one rendered text block.
	if text, ok := result.(string); ok {
		receipt, _ := parseBlackboxToolText(hold.t, text)
		return receipt, ""
	}
	hold.t.Fatalf("hold tool result is not rendered text: %T", result)
	return nil, ""
}

func (hold *holdProcess) write(frame map[string]any) {
	hold.t.Helper()
	encoded, err := json.Marshal(frame)
	if err != nil {
		hold.t.Fatal(err)
	}
	if _, err := hold.stdin.Write(append(encoded, '\n')); err != nil {
		hold.t.Fatal(err)
	}
}

func (hold *holdProcess) toolResult(method, input string) (any, string) {
	hold.t.Helper()
	hold.serial++
	hold.write(map[string]any{"kind": "tool_request", "id": hold.serial, "method": method, "input": json.RawMessage(input)})
	for {
		frame := hold.next()
		if frame["kind"] != "tool_response" {
			if frame["kind"] == "delivery_request" {
				hold.t.Fatalf("unexpected native delivery during %s: %v", method, frame)
			}
			continue
		}
		if frame["id"] != float64(hold.serial) {
			hold.t.Fatalf("response id = %v, want %d", frame["id"], hold.serial)
		}
		if message, _ := frame["error"].(string); message != "" {
			return nil, message
		}
		return frame["result"], ""
	}
}

func (hold *holdProcess) stop() {
	_ = hold.stdin.Close()
	select {
	case <-hold.exited:
	case <-time.After(15 * time.Second):
		hold.t.Fatal("hold did not exit")
	}
}

// For both shared-hold harnesses: ready has no member, nothing is enrolled
// until an explicit join, a restart of the same conversation reattaches
// automatically, and a different conversation never inherits the enrollment.
// Pi opts into content-free extension wake-ups, not native acceptance proofs.
func TestSharedHoldExplicitJoinAndResumeBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("process fixture")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "hold-join")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "connector", "amp", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")
	selected, err := project.Discover(context.Background(), projectPath)
	if err != nil {
		t.Fatal(err)
	}
	roomID := selected.Binding.ProjectID
	for _, harnessCase := range []struct {
		name, access string
		args         func(id string) []string
		first, other string
	}{
		{"amp", "push", func(id string) []string {
			return []string{"amp", "hold", "--thread-id", id, "--expected-room-id", roomID}
		},
			"T-a9941a55-3765-421e-972f-05dc1138c3a3", "T-b9941a55-3765-421e-972f-05dc1138c3a3"},
		{"pi", "push", func(id string) []string { return []string{"pi", "hold", "--session-id", id} },
			"c9941a55-3765-421e-972f-05dc1138c3a3", "d9941a55-3765-421e-972f-05dc1138c3a3"},
	} {
		t.Run(harnessCase.name, func(t *testing.T) {
			before := agentMemberCount(t, harness, projectPath)
			hold, ready := startHold(t, harness, projectPath, harnessCase.args(harnessCase.first)...)
			if ready["kind"] != "ready" || ready["native_subject"] != harnessCase.first || ready["member_id"] != nil {
				t.Fatalf("ready = %v", ready)
			}
			if _, message := hold.tool("status", `{}`); !strings.Contains(message, "has not joined") {
				t.Fatalf("unjoined status = %q", message)
			}
			if count := agentMemberCount(t, harness, projectPath); count != before {
				t.Fatalf("an unjoined hold created a member: %d -> %d", before, count)
			}
			joined, message := hold.tool("join", `{"idempotency_key":"join-`+harnessCase.name+`"}`)
			if message != "" || joined["outcome"] != "joined_ready" || joined["access"] != harnessCase.access {
				t.Fatalf("join = %v %q", joined, message)
			}
			memberID, _ := joined["member_id"].(string)
			hold.stop()

			resumed, _ := startHold(t, harness, projectPath, harnessCase.args(harnessCase.first)...)
			status, message := resumed.tool("status", `{}`)
			if message != "" || status["member_id"] != memberID {
				t.Fatalf("restart of a joined conversation = %v %q, want member %s", status, message, memberID)
			}
			resumed.stop()

			other, _ := startHold(t, harness, projectPath, harnessCase.args(harnessCase.other)...)
			if _, message := other.tool("status", `{}`); !strings.Contains(message, "has not joined") {
				t.Fatalf("a different conversation inherited the enrollment: %q", message)
			}
			other.stop()
			if count := agentMemberCount(t, harness, projectPath); count != before+1 {
				t.Fatalf("agent members = %d, want %d", count, before+1)
			}
		})
	}
}

// The real core and hold land P4 mail on Pi's native route (P4 contract at
// dev-notes 45a9548). Converted from the AT-185 oracle; what P4 retires:
//   - the unread-summary wake and `[complete: true]`: every landing is the
//     FMT-31 prompt with the full body (R-28, R-31, R-33);
//   - busy follow-up queueing: busy normal mail lands nothing until the turn
//     ends (R-26, DT-26);
//   - busy steer-queued: Pi's steer is a queued wake with no accepting signal
//     into the running turn (R-36), so busy urgent mail lands at turn end
//     (DT-26 "busy, no mid-turn input"; CanSteer needs a terminal-prompt
//     steer, ruled at dev-notes 5a92774);
//   - "only tool calls change read state": Seen comes from a landing accepted
//     by the app (R-40, DT-40) or from a tool read containing the whole body
//     (R-42); never from a summary, an excerpt or a cut landing (dev-notes
//     5a92774).
//
// Kept: idle mail uses the start route with an inp_ input; an inbox read
// does not acknowledge; only the explicit acknowledge tool does; and each
// message lands exactly once (R-39).
func TestPiMailboxWakesAndExplicitAcknowledgmentBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("process fixture")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "pi-mailbox-wake")
	harness.deferDown(t, projectPath)
	// Materialize a room binding; Pi is shipped by the session-manager
	// extension materializer, not by a `connector pi install` command.
	harness.mustRun(t, projectPath, "connector", "amp", "install")
	harness.mustRun(t, projectPath, "server", "up", "-d")
	hold, _ := startHold(t, harness, projectPath, "pi", "hold", "--session-id", "e9941a55-3765-421e-972f-05dc1138c3a3")
	joined, message := hold.tool("join", `{"idempotency_key":"pi-wake-join"}`)
	memberID, _ := joined["member_id"].(string)
	if message != "" || joined["access"] != "push" || memberID == "" {
		t.Fatalf("join = %v %q", joined, message)
	}
	channelID := blackboxChannelID(t, harness, projectPath, "global")
	hold.write(map[string]any{"kind": "native_status", "status": "idle", "observed_at": time.Now().UTC()})
	hold.write(map[string]any{"kind": "delivery_enable"})
	header := regexp.MustCompile(`^Teamup mail: 1 message · batch bat_[0-9a-z]{26}\n`)
	for _, route := range []struct{ name, activity, priority string }{
		{"idle-normal", "idle", "normal"},
		{"busy-normal", "busy", "normal"},
		{"busy-urgent", "busy", "urgent"},
	} {
		t.Run(route.name, func(t *testing.T) {
			hold.write(map[string]any{"kind": "native_status", "status": route.activity, "observed_at": time.Now().UTC()})
			// The input loop processes status synchronously before this tool.
			if _, message := hold.tool("status", `{}`); message != "" {
				t.Fatal(message)
			}
			body := "Private inbox content for " + route.name + ": quotes \" and a newline\nThe whole body lands."
			sent := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
				"--to", memberID, "--text", body, "--priority", route.priority, "--json"), memberID)
			if route.activity == "busy" {
				// R-26: nothing lands during the turn, whatever the priority.
				hold.quiet(3 * time.Second)
				hold.write(map[string]any{"kind": "native_status", "status": "idle", "observed_at": time.Now().UTC()})
			}
			turnEnd := time.Now()
			var wake map[string]any
			for wake == nil {
				frame := hold.next()
				if frame["kind"] == "membership" {
					continue
				}
				if frame["kind"] != "delivery_request" || frame["method"] != "pi/start-wake" {
					t.Fatalf("landing = %v, want pi/start-wake", frame)
				}
				wake = frame
			}
			if route.activity == "busy" && time.Since(turnEnd) > 3*time.Second {
				t.Errorf("mail waiting for the turn landed %s after it ended, want at once (urgent within 1 s)", time.Since(turnEnd))
			}
			text, _ := wake["text"].(string)
			item := "— " + sent.Message.ID + " · #global · "
			if !header.MatchString(text) || !strings.Contains(text, item) || !strings.Contains(text, body) {
				t.Fatalf("landing is not the FMT-31 prompt with item %q and the full body: %q", item, text)
			}
			if priority := strings.Contains(text, " · PRIORITY"); priority != (route.priority == "urgent") {
				t.Errorf("item line PRIORITY marker = %v for %s mail: %q", priority, route.priority, text)
			}
			inputID, _ := wake["input_id"].(string)
			if !strings.HasPrefix(inputID, "inp_") {
				t.Fatalf("wake input = %v", wake)
			}
			if state, seen := blackboxSeen(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" || seen {
				t.Fatalf("before the app accepted it: state %s seen %v, want unread and not Seen", state, seen)
			}
			hold.write(map[string]any{"kind": "delivery_response", "id": wake["id"], "input_id": inputID,
				"outcome": "succeeded", "code": "native_message_queued"})
			deadline := time.Now().Add(10 * time.Second)
			for {
				state, seen := blackboxSeen(t, harness, projectPath, sent.Message.ID, memberID)
				if state == "unread" && seen {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("an accepted landing must set Seen without acknowledging: state %s seen %v", state, seen)
				}
				time.Sleep(200 * time.Millisecond)
			}
			// R-39: the accepted landing is not repeated.
			hold.quiet(2 * time.Second)
			result, message := hold.toolResult("inbox", `{"limit":10}`)
			text, ok := result.(string)
			if message != "" || !ok || !strings.Contains(text, body) || !strings.Contains(text, sent.Message.ID) {
				t.Fatalf("inbox = %v %q", result, message)
			}
			if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
				t.Fatalf("inbox read acknowledged content: %s", state)
			}
			ack, message := hold.tool("acknowledge", `{"ids":["`+sent.Message.ID+`"]}`)
			if message != "" || ack == nil {
				t.Fatalf("acknowledge = %v %q", ack, message)
			}
			if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "acknowledged" {
				t.Fatalf("explicit acknowledge = %s", state)
			}
		})
	}
	seenNow := func(t *testing.T, id string) bool {
		t.Helper()
		state, seen := blackboxSeen(t, harness, projectPath, id, memberID)
		if state != "unread" {
			t.Fatalf("%s: state %s, want unread (only acknowledge acknowledges)", id, state)
		}
		return seen
	}
	acknowledge := func(t *testing.T, ids ...string) {
		t.Helper()
		ack, message := hold.tool("acknowledge", `{"ids":["`+strings.Join(ids, `","`)+`"]}`)
		if message != "" || ack == nil {
			t.Fatalf("acknowledge = %v %q", ack, message)
		}
	}
	// R-42, DT-40: a tool read containing the whole body sets Seen; a summary
	// (status) or an excerpt never does; mail read ahead in full never lands.
	t.Run("tool-reads", func(t *testing.T) {
		hold.write(map[string]any{"kind": "native_status", "status": "busy", "observed_at": time.Now().UTC()})
		if _, message := hold.tool("status", `{}`); message != "" {
			t.Fatal(message)
		}
		short := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
			"--to", memberID, "--text", "Short body read whole in the inbox.", "--json"), memberID)
		long := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
			"--to", memberID, "--text", strings.Repeat("x", 3000)+" tail-of-long", "--json"), memberID)
		if _, message := hold.tool("status", `{}`); message != "" {
			t.Fatal(message)
		}
		if seenNow(t, short.Message.ID) || seenNow(t, long.Message.ID) {
			t.Fatal("a summary set Seen")
		}
		result, message := hold.toolResult("inbox", `{"limit":10}`)
		text, ok := result.(string)
		if message != "" || !ok || !strings.Contains(text, "Short body read whole") || strings.Contains(text, "tail-of-long") {
			t.Fatalf("fixture precondition: the inbox shows the short body whole and the long one as an excerpt: %v %q", result, message)
		}
		if !seenNow(t, short.Message.ID) {
			t.Error("an inbox read containing the whole body must set Seen")
		}
		if seenNow(t, long.Message.ID) {
			t.Error("an excerpt on an inbox page must not set Seen")
		}
		result, message = hold.toolResult("message", `{"id":"`+long.Message.ID+`"}`)
		if text, ok := result.(string); message != "" || !ok || !strings.Contains(text, "tail-of-long") {
			t.Fatalf("message = %v %q", result, message)
		}
		if !seenNow(t, long.Message.ID) {
			t.Error("a message read containing the whole body must set Seen")
		}
		hold.write(map[string]any{"kind": "native_status", "status": "idle", "observed_at": time.Now().UTC()})
		hold.quiet(3 * time.Second) // both read ahead: nothing lands (R-42)
		acknowledge(t, short.Message.ID, long.Message.ID)
	})
	// R-32, DT-40: a body cut in the landing is not Seen when the landing is
	// accepted; reading it whole through the message tool sets Seen.
	t.Run("cut-landing", func(t *testing.T) {
		cut := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
			"--to", memberID, "--text", strings.Repeat("y", 5000)+" tail-of-cut", "--json"), memberID)
		var wake map[string]any
		for wake == nil {
			frame := hold.next()
			if frame["kind"] == "membership" {
				continue
			}
			if frame["kind"] != "delivery_request" || frame["method"] != "pi/start-wake" {
				t.Fatalf("landing = %v, want pi/start-wake", frame)
			}
			wake = frame
		}
		text, _ := wake["text"].(string)
		if !strings.Contains(text, "… Read the rest with the message tool: "+cut.Message.ID) || strings.Contains(text, "tail-of-cut") {
			t.Fatalf("a body over land_message_bytes must be cut with the pointer line: %q", text)
		}
		inputID, _ := wake["input_id"].(string)
		hold.write(map[string]any{"kind": "delivery_response", "id": wake["id"], "input_id": inputID,
			"outcome": "succeeded", "code": "native_message_queued"})
		hold.quiet(3 * time.Second)
		if seenNow(t, cut.Message.ID) {
			t.Error("a body shown cut must not be Seen when its landing is accepted")
		}
		if result, message := hold.toolResult("message", `{"id":"`+cut.Message.ID+`"}`); message != "" {
			t.Fatalf("message = %v %q", result, message)
		}
		if !seenNow(t, cut.Message.ID) {
			t.Error("reading the cut message whole must set Seen")
		}
		acknowledge(t, cut.Message.ID)
	})
	hold.stop()
}

// quiet fails if the hold sends a native delivery within d; other frames
// (membership) are skipped.
func (hold *holdProcess) quiet(d time.Duration) {
	hold.t.Helper()
	until := time.After(d)
	for {
		select {
		case frame, ok := <-hold.frames:
			if !ok {
				hold.t.Fatal("hold closed its output")
			}
			if frame["kind"] == "delivery_request" {
				hold.t.Fatalf("unexpected native delivery: %v", frame)
			}
		case <-until:
			return
		}
	}
}

// blackboxSeen returns the member's read state for the message and whether
// its Seen is set.
func blackboxSeen(t *testing.T, harness *runtimeHarness, projectPath, messageID, memberID string) (string, bool) {
	t.Helper()
	output := harness.mustRun(t, projectPath, "chat", "show", messageID, "--json")
	type readState struct {
		MemberID string  `json:"member_id"`
		State    string  `json:"state"`
		SeenAt   *string `json:"seen_at"`
	}
	var shown struct {
		ReadState []readState `json:"read_state"`
		Message   *struct {
			ReadState []readState `json:"read_state"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(output), &shown); err != nil {
		t.Fatalf("show %s: %v; output=%s", messageID, err, output)
	}
	states := shown.ReadState
	if shown.Message != nil {
		states = shown.Message.ReadState
	}
	for _, state := range states {
		if state.MemberID == memberID {
			return state.State, state.SeenAt != nil
		}
	}
	t.Fatalf("message %s has no read state for %s: %s", messageID, memberID, output)
	return "", false
}
