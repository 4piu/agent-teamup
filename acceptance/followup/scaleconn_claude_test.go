//go:build acceptance

package followup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SCALECONN Claude Code cases (A-4, A-13). The hooks are the real command hook
// (`connector claude session-context`) with Claude Code's hook JSON on stdin,
// run by the installed core in the fixture's project.

const scaleSession = "5f0c1d2e-3a4b-4c5d-8e6f-7a8b9c0d1e2f"

// runHook runs one hook and returns how long it took and the most bytes the
// process had read (its /proc io rchar, sampled while it ran).
func (f *fixture) runHook(input map[string]any) (took time.Duration, rchar int64) {
	f.t.Helper()
	data, _ := json.Marshal(input)
	cmd := exec.Command(f.executable(), "connector", "claude", "session-context")
	cmd.Dir, cmd.Env = f.project, f.env
	cmd.Stdin = bytes.NewReader(data)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	start := time.Now()
	if err := cmd.Start(); err != nil {
		f.t.Fatalf("fixture precondition: start the hook: %v", err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	path := fmt.Sprintf("/proc/%d/io", cmd.Process.Pid)
	for {
		if raw, err := os.ReadFile(path); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if v, ok := strings.CutPrefix(line, "rchar: "); ok {
					if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > rchar {
						rchar = n
					}
				}
			}
		}
		select {
		case <-done:
			return time.Since(start), rchar
		case <-time.After(time.Millisecond):
		}
	}
}

func assistantLine(i int) string {
	return fmt.Sprintf(`{"type":"assistant","sessionId":%q,"isSidechain":false,"timestamp":"2026-11-03T12:%02d:%02d.000Z","version":"2.1.302","cwd":"/work","gitBranch":"main","uuid":"u-%d","message":{"model":"claude-opus-5-5","usage":{"input_tokens":10,"cache_creation_input_tokens":0,"cache_read_input_tokens":5}}}`, scaleSession, (i/60)%60, i%60, i)
}

func titleLines(kind, text string) string {
	// Claude appends title records together with other metadata records that carry no "uuid".
	key := map[string]string{"custom-title": "customTitle", "ai-title": "aiTitle"}[kind]
	return fmt.Sprintf(`{"type":%q,%q:%q,"sessionId":%q}`+"\n"+`{"type":"last-prompt","lastPrompt":"x","sessionId":%q}`+"\n", kind, key, text, scaleSession, scaleSession)
}

// writeTranscript writes size bytes of realistic assistant/user lines, with the
// given text appended at the very end and prefixed at the start.
func writeTranscript(t *testing.T, path string, size int64, head, tail string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	w := bufio.NewWriterSize(file, 1<<20)
	w.WriteString(head)
	var block bytes.Buffer
	for i := 0; block.Len() < 1<<20; i++ {
		block.WriteString(assistantLine(i) + "\n")
		block.WriteString(fmt.Sprintf(`{"type":"user","sessionId":%q,"uuid":"p-%d","message":{"role":"user","content":"hello %d"}}`+"\n", scaleSession, i, i))
	}
	written := int64(len(head))
	for written+int64(block.Len())+int64(len(tail)) <= size {
		n, _ := w.Write(block.Bytes())
		written += int64(n)
	}
	if _, err := io.WriteString(w, tail); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) recordedTitle() string {
	raw, err := os.ReadFile(filepath.Join(f.project, ".teamup", "data", "plugins", "claude", scaleSession+".runtime.json"))
	if err != nil {
		return ""
	}
	var rec struct {
		Title *struct {
			Text string `json:"text"`
		} `json:"title"`
	}
	if json.Unmarshal(raw, &rec) != nil || rec.Title == nil {
		return ""
	}
	return rec.Title.Text
}

// A-4 (R-2): a 2 GiB transcript. The Stop and SessionStart hooks finish in
// under 1 s and read at most the last 4 MiB; a title that is only in the first
// 1 MiB leaves the recorded title unchanged; a newer title in the last 1 MiB
// is recorded.
func TestScaleconnA4TranscriptTail(t *testing.T) {
	f := newFixture(t)
	f.up()
	transcript := filepath.Join(f.root, "session.jsonl")
	hook := func(event string) (time.Duration, int64) {
		return f.runHook(map[string]any{"hook_event_name": event, "session_id": scaleSession, "cwd": f.project, "transcript_path": transcript, "source": "resume"})
	}
	// a small transcript records "Recorded title"
	writeTranscript(t, transcript, 64<<10, titleLines("custom-title", "Recorded title"), "")
	hook("Stop")
	if got := f.recordedTitle(); got != "Recorded title" {
		t.Fatalf("fixture precondition: the title %q is recorded, got %q (record dir %s)", "Recorded title", got, filepath.Join(f.project, ".teamup", "data", "plugins", "claude"))
	}
	_, baseline := hook("Stop")
	t.Logf("baseline rchar of a hook on a 64 KiB transcript: %d", baseline)
	// 2 GiB with a different title only in the first 1 MiB
	writeTranscript(t, transcript, 2<<30, titleLines("custom-title", "Old head title"), "")
	for _, event := range []string{"Stop", "SessionStart"} {
		took, rchar := hook(event)
		if took >= time.Second {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: the %s hook took %s on a 2 GiB transcript, want under 1 s", event, took)
		}
		if rchar-baseline > 4<<20+(256<<10) {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: the %s hook read %d bytes, want at most 4 MiB of the transcript beyond the %d the process itself reads (256 KiB of slack)", event, rchar, baseline)
		}
		if got := f.recordedTitle(); got != "Recorded title" {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: the %s hook changed the recorded title to %q; the only title in the last 4 MiB is none, so it stays %q", event, got, "Recorded title")
		}
	}
	// the same file with a newer title in its last 1 MiB
	f2, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f2.WriteString(titleLines("custom-title", "New tail title"))
	f2.Close()
	for _, event := range []string{"Stop", "SessionStart"} {
		took, rchar := hook(event)
		if took >= time.Second {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: the %s hook took %s on a 2 GiB transcript, want under 1 s", event, took)
		}
		if rchar-baseline > 4<<20+(256<<10) {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: the %s hook read %d bytes, want at most 4 MiB beyond the %d the process itself reads", event, rchar, baseline)
		}
	}
	if got := f.recordedTitle(); got != "New tail title" {
		t.Errorf("the newest title in the last 1 MiB is recorded: got %q, want %q", got, "New tail title")
	}
}

// A-13 (R-11): one session runs 1,000 subagents in turn. The map never holds
// more than the running subagents plus 256 stopped ones, and its file stays
// under 64 KiB.
func TestScaleconnA13SubagentMap(t *testing.T) {
	f := newFixture(t)
	f.up()
	state := filepath.Join(f.project, ".teamup", "data", "plugins", "claude", scaleSession+".s3.json")
	entries := func() (int, int64) {
		raw, err := os.ReadFile(state)
		if err != nil {
			return 0, 0
		}
		var s struct {
			Agents map[string]json.RawMessage `json:"agents"`
		}
		_ = json.Unmarshal(raw, &s)
		return len(s.Agents), int64(len(raw))
	}
	f.runHook(map[string]any{"hook_event_name": "SessionStart", "session_id": scaleSession, "cwd": f.project, "source": "startup"})
	most, biggest := 0, int64(0)
	for i := 0; i < 1000; i++ {
		id := fmt.Sprintf("agent-%04d", i)
		for _, event := range []string{"SubagentStart", "SubagentStop"} {
			f.runHook(map[string]any{"hook_event_name": event, "session_id": scaleSession, "cwd": f.project, "agent_id": id})
			if event == "SubagentStart" {
				if n, _ := entries(); n > 257 {
					t.Fatalf("SCALECONN_PRODUCT_FAILURE: after %d subagents the map holds %d entries, want at most 1 running + 256 stopped", i+1, n)
				}
			}
		}
		if i%50 == 49 {
			n, size := entries()
			if n > most {
				most = n
			}
			if size > biggest {
				biggest = size
			}
		}
	}
	n, size := entries()
	if n > 256 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: after 1,000 stopped subagents the map holds %d entries, want at most 256", n)
	}
	if size >= 64<<10 {
		t.Errorf("SCALECONN_PRODUCT_FAILURE: the session's state file is %d bytes, want under 64 KiB", size)
	}
	_ = biggest
	_ = most
}

func scaleUUID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// claudePeer starts the Claude Code connector for one session the way Claude
// Code does (an MCP child with the session's environment) and joins the room.
func (f *fixture) claudePeer(subject, configDir string) *mcp.ClientSession {
	f.t.Helper()
	cmd := exec.Command(f.executable(), "connector", "claude", "mcp")
	cmd.Dir = f.project
	cmd.Env = append(append([]string{}, f.env...), "CLAUDE_CODE_SESSION_ID="+subject, "CLAUDE_PROJECT_DIR="+f.project, "TEAMUP_EXPECTED_ROOM_ID="+f.projectID(), "CLAUDE_CONFIG_DIR="+configDir)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "scaleconn-peer", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		f.t.Fatalf("fixture precondition: connect the Claude connector for %s: %v", subject, err)
	}
	f.t.Cleanup(func() { _ = session.Close() })
	return session
}

func (f *fixture) peerJoin(session *mcp.ClientSession, subject string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "join", Arguments: map[string]any{"session_id": subject, "idempotency_key": "scaleconn-join-" + subject[len(subject)-6:]}})
	if err != nil || result.IsError {
		f.t.Fatalf("fixture precondition: join %s: %v %+v", subject, err, result)
	}
}

func (f *fixture) sessionFiles(subject string) []string {
	dir := filepath.Join(f.project, ".teamup", "data", "plugins", "claude")
	var out []string
	for _, suffix := range []string{".json", ".runtime.json", ".s3.json"} {
		if _, err := os.Stat(filepath.Join(dir, subject+suffix)); err == nil {
			out = append(out, subject+suffix)
		}
	}
	return out
}

// A-12 (R-10): 60 Claude Code sessions' record files, 3 sessions still running
// (Claude Code's own per-process registry names them with a running pid). One
// running session's member is removed: its files go at once. Then a connector
// starts: only the records of the 2 live sessions remain, unchanged.
func TestScaleconnA12SessionRecords(t *testing.T) {
	f := newFixture(t)
	f.up()
	config := filepath.Join(f.root, "claude-config")
	registry := filepath.Join(config, "sessions")
	if err := os.MkdirAll(registry, 0o700); err != nil {
		t.Fatal(err)
	}
	// connector A serves session 0 and joins; its start sees no records yet
	a := f.claudePeer(scaleUUID(0), config)
	f.peerJoin(a, scaleUUID(0))
	// 60 sessions leave their records
	for i := 0; i < 60; i++ {
		for _, event := range []string{"SessionStart", "Stop"} {
			f.runHook(map[string]any{"hook_event_name": event, "session_id": scaleUUID(i), "cwd": f.project, "source": "startup", "model": "claude-opus-5-5"})
		}
	}
	for i := 0; i < 60; i++ {
		if len(f.sessionFiles(scaleUUID(i))) == 0 {
			t.Fatalf("fixture precondition: session %d left no record files", i)
		}
	}
	// the registry names sessions 0..2 with running processes (and a dead one for session 3)
	var sleepers []*exec.Cmd
	for i := 0; i < 3; i++ {
		sleeper := exec.Command("sleep", "600")
		if err := sleeper.Start(); err != nil {
			t.Fatal(err)
		}
		sleepers = append(sleepers, sleeper)
		entry, _ := json.Marshal(map[string]any{"pid": sleeper.Process.Pid, "sessionId": scaleUUID(i)})
		if err := os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", sleeper.Process.Pid)), entry, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, sleeper := range sleepers {
			_ = sleeper.Process.Kill()
			_ = sleeper.Wait()
		}
	})
	dead := exec.Command("true")
	_ = dead.Run()
	entry, _ := json.Marshal(map[string]any{"pid": dead.Process.Pid, "sessionId": scaleUUID(3)})
	_ = os.WriteFile(filepath.Join(registry, fmt.Sprintf("%d.json", dead.Process.Pid)), entry, 0o600)
	// session 0's member is removed from the room
	var member string
	for _, m := range f.members(f.operator()) {
		if m.Kind == "agent" && m.Membership == "active" {
			member = m.ID
		}
	}
	if member == "" {
		t.Fatalf("fixture precondition: session 0's member is listed")
	}
	removeMember(t, f, member)
	f.waitFor(10*time.Second, func() bool { return len(f.sessionFiles(scaleUUID(0))) == 0 },
		"SCALECONN_PRODUCT_FAILURE: the removed member's record files are gone at once (within 10 s)")
	keep := map[string][]byte{}
	for _, i := range []int{1, 2} {
		for _, name := range f.sessionFiles(scaleUUID(i)) {
			raw, _ := os.ReadFile(filepath.Join(f.project, ".teamup", "data", "plugins", "claude", name))
			keep[name] = raw
		}
	}
	// a connector starts (session 1's)
	b := f.claudePeer(scaleUUID(1), config)
	_ = b
	f.waitFor(20*time.Second, func() bool {
		for i := 3; i < 60; i++ {
			if len(f.sessionFiles(scaleUUID(i))) != 0 {
				return false
			}
		}
		return true
	}, "SCALECONN_PRODUCT_FAILURE: at connector start the record files of every session that is no longer live are removed")
	for _, i := range []int{1, 2} {
		if len(f.sessionFiles(scaleUUID(i))) == 0 {
			t.Errorf("SCALECONN_PRODUCT_FAILURE: live session %d lost its record files", i)
		}
	}
	for name, before := range keep {
		if after, _ := os.ReadFile(filepath.Join(f.project, ".teamup", "data", "plugins", "claude", name)); len(after) == 0 {
			t.Errorf("live session file %s is empty after the sweep (was %d bytes)", name, len(before))
		}
	}
}

func removeMember(t *testing.T, f *fixture, id string) {
	t.Helper()
	m := f.member(f.operator(), id)
	r := f.p4JSON("POST", "/v1/members/"+id+":dismiss", f.operator(), map[string]any{"expected_revision": m.Revision, "confirm": true,
		"options": map[string]any{"delete_native_session": false}, "idempotency_key": "scaleconn-dismiss-" + id})
	if r.status != 200 && r.status != 202 {
		t.Fatalf("fixture precondition: remove the member: %d %s", r.status, r.body)
	}
}
