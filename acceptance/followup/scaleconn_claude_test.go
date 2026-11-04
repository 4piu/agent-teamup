//go:build acceptance

package followup

import (
	"bufio"
	"bytes"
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
