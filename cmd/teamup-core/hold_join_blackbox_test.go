//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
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

// The real core and hold choose the native route. AT-185 permits complete
// actionable content on the idle native start; busy follow-up/steer remain
// exact summaries. Only explicit tool calls change read/ack state. This keeps
// the existing generic-hold regression; it adds no shipping-harness claim.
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
	for _, route := range []struct{ activity, priority, method string }{
		{"idle", "normal", "pi/start-wake"},
		{"busy", "normal", "pi/follow-up"},
		{"busy", "urgent", "pi/steer-queued"},
	} {
		t.Run(route.method, func(t *testing.T) {
			hold.write(map[string]any{"kind": "native_status", "status": route.activity, "observed_at": time.Now().UTC()})
			// The input loop processes status synchronously before this tool.
			if _, message := hold.tool("status", `{}`); message != "" {
				t.Fatal(message)
			}
			body := "Private inbox content for " + route.method + ": quotes \" and a newline\nOnly an inbox read may expose this."
			sent := decodeBlackboxAdmission(t, harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID,
				"--to", memberID, "--text", body, "--priority", route.priority, "--json"), memberID)
			summary := blackboxUnreadSummary(t, harness, projectPath, sent.Message.SenderMemberID)
			if route.priority == "urgent" {
				summary = strings.Replace(summary, "1 unread;", "1 unread (1 priority);", 1)
				summary = strings.Replace(summary, ". Read inbox.", "; priority IDs: "+sent.Message.ID+". Read inbox.", 1)
			}
			var wake map[string]any
			for wake == nil {
				frame := hold.next()
				if frame["kind"] == "membership" {
					continue
				}
				if frame["kind"] != "delivery_request" || frame["method"] != route.method {
					t.Fatalf("wake = %v, want %s", frame, route.method)
				}
				text, ok := frame["text"].(string)
				if route.activity == "idle" && route.method == "pi/start-wake" {
					if !ok || !strings.HasPrefix(text, summary+"\n") || !strings.Contains(text, body) || !strings.Contains(text, sent.Message.ID) || !strings.Contains(text, "[complete: true]") {
						t.Fatalf("eligible idle start lacks complete actionable mail: %v", frame)
					}
				} else if !ok || text != summary {
					t.Fatalf("queue/steer wake = %v, want exact summary %q", frame, summary)
				}
				wake = frame
			}
			inputID, _ := wake["input_id"].(string)
			if !strings.HasPrefix(inputID, "inp_") {
				t.Fatalf("wake input = %v", wake)
			}
			hold.write(map[string]any{"kind": "delivery_response", "id": wake["id"], "input_id": inputID,
				"outcome": "succeeded", "code": "native_message_queued"})
			if state := blackboxReadState(t, harness, projectPath, sent.Message.ID, memberID); state != "unread" {
				t.Fatalf("wake acknowledged content: %s", state)
			}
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
	hold.stop()
}
