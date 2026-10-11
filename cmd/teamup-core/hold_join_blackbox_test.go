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
	hold.t.Helper()
	hold.serial++
	request, _ := json.Marshal(map[string]any{"kind": "tool_request", "id": hold.serial, "method": method, "input": json.RawMessage(input)})
	if _, err := hold.stdin.Write(append(request, '\n')); err != nil {
		hold.t.Fatal(err)
	}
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
		// Join stays structured; every other tool result is one text whose
		// receipt is parsed here.
		if text, ok := frame["result"].(string); ok {
			receipt, _ := parseBlackboxToolText(hold.t, text)
			return receipt, ""
		}
		result, _ := frame["result"].(map[string]any)
		return result, ""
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
// Pi's native acceptance boundary is unproven, so its join reports pull-only.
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
		{"pi", "pull_only", func(id string) []string { return []string{"pi", "hold", "--session-id", id} },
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
