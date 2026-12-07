//go:build acceptance

package followup

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Spec STATUSBOUND acceptance: with the room server paused
// (SIGSTOP) and its connections open, a connector's `status` answers within
// 40 s (+1 s) with `The room isn't reachable right now. Try again.`; after
// SIGCONT the next `status` and a `send` work on the same connector process.
var connectedText = regexp.MustCompile(`"connected":\s*true`)

const unreachable = "The room isn't reachable right now. Try again."

// pauseRoom stops the fixture's server (not killing it: its connections stay
// open) and resumes it at cleanup, before the fixture stops it.
func pauseRoom(t *testing.T, f *fixture) (resume func()) {
	t.Helper()
	var status struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal([]byte(f.must("status", "--json")), &status); err != nil || status.PID <= 0 {
		t.Fatalf("fixture precondition: the server's pid: %v", err)
	}
	exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(status.PID), "exe"))
	if err != nil || exe != f.selectedCore() {
		t.Fatalf("fixture precondition: pid %d is not this fixture's core: %q %v", status.PID, exe, err)
	}
	stopped := false
	resume = func() {
		if stopped {
			stopped = false
			_ = syscall.Kill(status.PID, syscall.SIGCONT)
		}
	}
	t.Cleanup(resume)
	if err := syscall.Kill(status.PID, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	stopped = true
	return resume
}

// callWithin calls a connector tool with a 60 s limit and says how long it took.
func callWithin(session *mcp.ClientSession, name string, args map[string]any, meta mcp.Meta) (text string, failed bool, took time.Duration, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	start := time.Now()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args, Meta: meta})
	took = time.Since(start)
	if err != nil {
		return "", true, took, err
	}
	var parts []string
	for _, part := range result.Content {
		if p, ok := part.(*mcp.TextContent); ok {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, "\n"), result.IsError, took, nil
}

func expectUnreachable(t *testing.T, who string, text string, failed bool, took time.Duration, err error) {
	t.Helper()
	switch {
	case err != nil:
		t.Errorf("STATUSBOUND_PRODUCT_FAILURE: %s status did not answer within 41 s (the call ended after %s with: %v)", who, took.Round(time.Second), err)
	case took > 41*time.Second:
		t.Errorf("STATUSBOUND_PRODUCT_FAILURE: %s status answered after %s, want within 40 s (+1 s)", who, took.Round(time.Second))
	case !failed || strings.TrimSpace(text) != unreachable:
		t.Errorf("STATUSBOUND_PRODUCT_FAILURE: %s status answered (error=%v) %q, want the tool error %q", who, failed, text, unreachable)
	default:
		t.Logf("%s status answered the tool error after %s", who, took.Round(100*time.Millisecond))
	}
}

func humanMember(t *testing.T, f *fixture) string {
	t.Helper()
	for _, m := range f.members(f.operator()) {
		if m.Kind == "human" {
			return m.ID
		}
	}
	t.Fatal("fixture precondition: a human member")
	return ""
}

// And for the person-run Claude Code connector.
func TestStatusboundClaudePausedRoom(t *testing.T) {
	f := newFixture(t)
	f.up()
	config := filepath.Join(f.root, "claude-config")
	if err := os.MkdirAll(filepath.Join(config, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	subject := scaleUUID(7)
	peer := f.claudePeer(subject, config)
	f.peerJoin(peer, subject)
	if text, failed, _, err := callWithin(peer, "status", map[string]any{"session_id": subject}, nil); err != nil || failed || !connectedText.MatchString(text) {
		t.Fatalf("fixture precondition: status works before the pause: %v %v %q", err, failed, text)
	}
	membersBefore := len(f.members(f.operator()))
	resume := pauseRoom(t, f)
	text, failed, took, err := callWithin(peer, "status", map[string]any{"session_id": subject}, nil)
	expectUnreachable(t, "Claude Code", text, failed, took, err)
	resume()
	// the same connector process works again; no session was created by the expired call
	f.waitFor(20*time.Second, func() bool {
		text, failed, _, err := callWithin(peer, "status", map[string]any{"session_id": subject}, nil)
		return err == nil && !failed && connectedText.MatchString(text)
	}, "STATUSBOUND_PRODUCT_FAILURE: status works again on the same connector after the room answers")
	args := map[string]any{"session_id": subject, "idempotency_key": "statusbound-claude-send", "channel_id": f.channelID(f.operator()), "recipient_member_ids": []string{humanMember(t, f)}, "text": "after the pause"}
	if text, failed, _, err := callWithin(peer, "send", args, nil); err != nil || failed {
		t.Errorf("STATUSBOUND_PRODUCT_FAILURE: send after the room answers again: %v %v %q", err, failed, text)
	}
	if n := len(f.members(f.operator())); n != membersBefore {
		t.Errorf("STATUSBOUND_PRODUCT_FAILURE: the expired call created a member (%d before, %d after)", membersBefore, n)
	}
}

// Codex calls expire while the room is paused and recover on the same connector.
func TestStatusboundCodexPausedRoom(t *testing.T) {
	f := newFixture(t)
	f.up()
	h := newCodexHome(t)
	day := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	thread := uuidV7(day, 7)
	h.rollout(t, thread, day)
	peer, _ := f.codexPeer(h)
	f.codexJoin(peer, thread)
	meta := mcp.Meta{"threadId": thread}
	if text, failed, _, err := callWithin(peer, "status", map[string]any{}, meta); err != nil || failed || !connectedText.MatchString(text) {
		t.Fatalf("fixture precondition: status works before the pause: %v %v %q", err, failed, text)
	}
	membersBefore := len(f.members(f.operator()))
	resume := pauseRoom(t, f)
	text, failed, took, err := callWithin(peer, "status", map[string]any{}, meta)
	expectUnreachable(t, "Codex", text, failed, took, err)
	resume()
	f.waitFor(20*time.Second, func() bool {
		text, failed, _, err := callWithin(peer, "status", map[string]any{}, meta)
		return err == nil && !failed && connectedText.MatchString(text)
	}, "STATUSBOUND_PRODUCT_FAILURE: status works again on the same connector after the room answers")
	args := map[string]any{"idempotency_key": "statusbound-codex-send", "channel_id": f.channelID(f.operator()), "recipient_member_ids": []string{humanMember(t, f)}, "text": "after the pause"}
	if text, failed, _, err := callWithin(peer, "send", args, meta); err != nil || failed {
		t.Errorf("STATUSBOUND_PRODUCT_FAILURE: send after the room answers again: %v %v %q", err, failed, text)
	}
	if n := len(f.members(f.operator())); n != membersBefore {
		t.Errorf("STATUSBOUND_PRODUCT_FAILURE: the expired call created a member (%d before, %d after)", membersBefore, n)
	}
	_ = fmt.Sprint
}
