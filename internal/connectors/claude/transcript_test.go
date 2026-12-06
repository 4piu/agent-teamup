package claude

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func transcriptAssistantLine(at, model, branch string, sidechain bool) string {
	side := "false"
	if sidechain {
		side = "true"
	}
	return `{"type":"assistant","sessionId":"` + testSessionID + `","isSidechain":` + side + `,"timestamp":"` + at + `","version":"2.1.296","cwd":"/work","gitBranch":"` + branch +
		`","effort":"medium","message":{"model":"` + model + `","usage":{"input_tokens":2,"cache_creation_input_tokens":600,"cache_read_input_tokens":276000,"output_tokens":80}}}`
}

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The last main-conversation assistant record wins: later sidechain,
// user and other records are skipped, and so is a partial last line.
func TestTranscriptLastMainAssistant(t *testing.T) {
	path := writeTranscript(t,
		transcriptAssistantLine("2026-10-12T02:00:00Z", "first", "main", false)+"\n",
		transcriptAssistantLine("2026-10-12T02:01:00Z", "wanted", "main", false)+"\n",
		transcriptAssistantLine("2026-10-12T02:02:00Z", "subagent", "main", true)+"\n",
		`{"type":"user","message":{"content":"assistant"}}`+"\n",
		`{"type":"cost-state","totalCostUSD":1}`+"\n",
		`not json "assistant"`+"\n",
		transcriptAssistantLine("2026-10-12T02:03:00Z", "partial", "main", false)[:40],
	)
	record, found, err := lastTranscriptAssistant(path, testSessionID)
	if err != nil || !found || record.Message.Model != "wanted" {
		t.Fatalf("record = %+v %v %v", record, found, err)
	}
	patch, err := transcriptRuntime(record)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 12, 2, 1, 0, 0, time.UTC)
	if patch.Model == nil || patch.Model.ID != "wanted" || *patch.Model.Effort != "medium" || !patch.Model.ObservedAt.Equal(at) ||
		patch.Model.Source != "claude.transcript" {
		t.Fatalf("model = %+v", patch.Model)
	}
	if patch.Context == nil || patch.Context.UsedTokens != 276602 || patch.Context.WindowTokens != nil {
		t.Fatalf("context = %+v", patch.Context)
	}
	if *patch.Harness.Version != "2.1.296" || patch.Cwd.Path != "/work" || patch.Branch.Name != "main" {
		t.Fatalf("harness/cwd/branch = %+v %+v %+v", patch.Harness, patch.Cwd, patch.Branch)
	}
	if len(patch.Limits) != 0 || patch.SessionCost != nil {
		t.Fatal("limits or cost invented")
	}
}

// Records spanning chunk boundaries, and a record larger than one chunk,
// are read whole; an empty branch is omitted; no assistant record is found
// as none.
func TestTranscriptBackwardReadAcrossChunks(t *testing.T) {
	large := transcriptAssistantLine("2026-10-12T02:01:00Z", "large", "", false)
	large = strings.Replace(large, `"cwd":"/work"`, `"cwd":"/work","pad":"`+strings.Repeat("y", 3*transcriptChunkSize)+`"`, 1)
	filler := `{"type":"user","message":{"content":"` + strings.Repeat("x", transcriptChunkSize/3) + `"}}` + "\n"
	path := writeTranscript(t, large+"\n", filler, filler, filler, filler)
	record, found, err := lastTranscriptAssistant(path, testSessionID)
	if err != nil || !found || record.Message.Model != "large" {
		t.Fatalf("record = %+v %v %v", record.Message, found, err)
	}
	if patch, _ := transcriptRuntime(record); patch.Branch != nil {
		t.Fatalf("empty branch recorded: %+v", patch.Branch)
	}
	none := writeTranscript(t, filler, filler, filler, filler)
	if _, found, err := lastTranscriptAssistant(none, testSessionID); err != nil || found {
		t.Fatalf("found %v err %v in a transcript without an assistant record", found, err)
	}
	empty := writeTranscript(t)
	if _, found, err := lastTranscriptAssistant(empty, testSessionID); err != nil || found {
		t.Fatalf("empty transcript: found %v err %v", found, err)
	}
}

// Stop and SessionStart record the transcript's items; a missing transcript
// records nothing and the hook still succeeds.
func TestStopHookRecordsTranscriptRuntime(t *testing.T) {
	root := statusLineProject(t)
	transcript := writeTranscript(t, transcriptAssistantLine("2026-10-12T02:01:00Z", "claude-opus-5-5", "main", false)+"\n")
	hook := `{"session_id":"` + testSessionID + `","hook_event_name":"Stop","cwd":` + strconv.Quote(root) + `,"transcript_path":` + strconv.Quote(transcript) + `}`
	if err := RunSessionContext(strings.NewReader(hook), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	patch, found, err := readRuntimeRecord(root, testSessionID)
	if err != nil || !found || patch.Model == nil || patch.Model.ID != "claude-opus-5-5" || patch.Context == nil {
		t.Fatalf("record = %+v %v %v", patch, found, err)
	}
	other := statusLineProject(t)
	missing := `{"session_id":"` + testSessionID + `","hook_event_name":"SessionStart","source":"resume","cwd":` + strconv.Quote(other) + `,"transcript_path":` + strconv.Quote(filepath.Join(other, "none.jsonl")) + `}`
	var diagnostics strings.Builder
	if err := RunSessionContext(strings.NewReader(missing), io.Discard, &diagnostics); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := readRuntimeRecord(other, testSessionID); found || diagnostics.Len() != 0 {
		t.Fatalf("missing transcript: found %v diagnostics %q", found, diagnostics.String())
	}
}

// Only the session's own main records count: another session's record and
// one without an explicit isSidechain:false are skipped.
func TestTranscriptRecordsAreBoundToTheSession(t *testing.T) {
	wanted := transcriptAssistantLine("2026-10-12T02:01:00Z", "wanted", "main", false)
	otherSession := strings.Replace(transcriptAssistantLine("2026-10-12T02:02:00Z", "other-session", "main", false), testSessionID, "123e4567-e89b-12d3-a456-426614174999", 1)
	noSidechain := strings.Replace(transcriptAssistantLine("2026-10-12T02:03:00Z", "no-sidechain", "main", false), `"isSidechain":false,`, "", 1)
	noSession := strings.Replace(transcriptAssistantLine("2026-10-12T02:04:00Z", "no-session", "main", false), `"sessionId":"`+testSessionID+`",`, "", 1)
	path := writeTranscript(t, wanted+"\n", otherSession+"\n", noSidechain+"\n", noSession+"\n")
	record, found, err := lastTranscriptAssistant(path, testSessionID)
	if err != nil || !found || record.Message.Model != "wanted" {
		t.Fatalf("record = %+v %v %v", record.Message, found, err)
	}
}

// Usage without all three input counters is unknown: no context item, while
// the record's other items stay.
func TestTranscriptMissingUsageIsNotZero(t *testing.T) {
	for name, usage := range map[string]string{
		"no usage":      `"usage":null`,
		"model only":    `"usage":{}`,
		"missing cache": `"usage":{"input_tokens":2,"cache_read_input_tokens":5}`,
		"missing input": `"usage":{"cache_creation_input_tokens":2,"cache_read_input_tokens":5}`,
	} {
		line := strings.Replace(transcriptAssistantLine("2026-10-12T02:01:00Z", "m", "main", false),
			`"usage":{"input_tokens":2,"cache_creation_input_tokens":600,"cache_read_input_tokens":276000,"output_tokens":80}`, usage, 1)
		record, found, err := lastTranscriptAssistant(writeTranscript(t, line+"\n"), testSessionID)
		if err != nil || !found {
			t.Fatalf("%s: found %v err %v", name, found, err)
		}
		patch, _ := transcriptRuntime(record)
		if patch.Context != nil || patch.Model == nil || patch.Harness == nil {
			t.Fatalf("%s: patch = %+v", name, patch)
		}
	}
}

// Transcript and status-line items merge by time in both directions, a
// context item whole; a newer SessionStart model survives an older
// transcript record on resume.
func TestTranscriptAndStatusLineOrdering(t *testing.T) {
	root := statusLineProject(t)
	at := func(minute int) time.Time { return time.Date(2026, 10, 12, 2, minute, 0, 0, time.UTC) }
	window := int64(200000)
	statusLine := connectorchat.RuntimePatch{Context: &connectorchat.RuntimeContext{UsedTokens: 10, WindowTokens: &window, ObservedAt: at(1), Source: "claude.statusline"}}
	if err := writeRuntimeRecord(root, testSessionID, statusLine, true); err != nil {
		t.Fatal(err)
	}
	stop := func(minute int, model string) {
		t.Helper()
		transcript := writeTranscript(t, transcriptAssistantLine(at(minute).Format(time.RFC3339), model, "main", false)+"\n")
		hook := `{"session_id":"` + testSessionID + `","hook_event_name":"Stop","cwd":` + strconv.Quote(root) + `,"transcript_path":` + strconv.Quote(transcript) + `}`
		if err := RunSessionContext(strings.NewReader(hook), io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	stop(2, "newer")
	record, _, _ := readRuntimeRecord(root, testSessionID)
	if record.Context.UsedTokens != 276602 || record.Context.WindowTokens != nil || record.Context.Source != "claude.transcript" {
		t.Fatalf("a newer transcript context did not replace the status-line item whole: %+v", record.Context)
	}
	newer := connectorchat.RuntimePatch{Context: &connectorchat.RuntimeContext{UsedTokens: 20, WindowTokens: &window, ObservedAt: at(4), Source: "claude.statusline"},
		Model: &connectorchat.RuntimeModel{ID: "session-start", ObservedAt: at(4), Source: "claude.hook.session_start"}}
	if err := writeRuntimeRecord(root, testSessionID, newer, true); err != nil {
		t.Fatal(err)
	}
	stop(3, "older")
	record, _, _ = readRuntimeRecord(root, testSessionID)
	if record.Context.UsedTokens != 20 || record.Model.ID != "session-start" {
		t.Fatalf("an older transcript record replaced newer items: %+v %+v", record.Context, record.Model)
	}
}

// An unterminated last line spanning several chunks is skipped whole, never
// read as a record.
func TestTranscriptUnterminatedTailAcrossChunks(t *testing.T) {
	old := transcriptAssistantLine("2026-10-12T02:01:00Z", "old", "main", false) + "\n"
	partial := transcriptAssistantLine("2026-10-12T02:02:00Z", "partial", "main", false) + strings.Repeat(" ", 2*transcriptChunkSize)
	record, found, err := lastTranscriptAssistant(writeTranscript(t, old, partial), testSessionID)
	if err != nil || !found || record.Message.Model != "old" {
		t.Fatalf("record = %+v %v %v", record.Message, found, err)
	}
	if _, found, err := lastTranscriptAssistant(writeTranscript(t, partial), testSessionID); err != nil || found {
		t.Fatalf("an unterminated only line was read: found %v err %v", found, err)
	}
}

// Negative or overflowing counters make no context item; other items stay.
func TestTranscriptInvalidCountersAreRefused(t *testing.T) {
	for name, usage := range map[string]string{
		"negative": `"usage":{"input_tokens":-1,"cache_creation_input_tokens":0,"cache_read_input_tokens":10}`,
		"overflow": `"usage":{"input_tokens":9223372036854775807,"cache_creation_input_tokens":9223372036854775807,"cache_read_input_tokens":9223372036854775807}`,
	} {
		line := strings.Replace(transcriptAssistantLine("2026-10-12T02:01:00Z", "m", "main", false),
			`"usage":{"input_tokens":2,"cache_creation_input_tokens":600,"cache_read_input_tokens":276000,"output_tokens":80}`, usage, 1)
		record, found, err := lastTranscriptAssistant(writeTranscript(t, line+"\n"), testSessionID)
		if err != nil || !found {
			t.Fatalf("%s: found %v err %v", name, found, err)
		}
		patch, problems := transcriptRuntime(record)
		if patch.Context != nil || problems == nil || patch.Model == nil {
			t.Fatalf("%s: patch %+v problems %v", name, patch, problems)
		}
	}
}

// A hook reads only the last transcriptTailWindow bytes: a title or assistant
// record before the window is not seen, one inside it is, and the window's
// partial first line is never parsed.
func TestTranscriptReadIsBoundedToTheTailWindow(t *testing.T) {
	meta := func(kind, field, text string) string {
		return `{"type":"` + kind + `","` + field + `":"` + text + `","sessionId":"` + testSessionID + `"}` + "\n"
	}
	user := `{"type":"user","uuid":"u1","sessionId":"` + testSessionID + `"}` + "\n"
	filler := `{"type":"user","uuid":"f","message":{"content":"` + strings.Repeat("x", 1000) + `"}}` + "\n"
	build := func(head, tail string) string {
		path := filepath.Join(t.TempDir(), "session.jsonl")
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		file.WriteString(head)
		for written := 0; written < transcriptTailWindow+len(filler); written += len(filler) {
			file.WriteString(filler)
		}
		file.WriteString(tail)
		return path
	}
	old := meta("custom-title", "customTitle", "Old") + user + transcriptAssistantLine("2026-10-12T02:01:00Z", "old", "main", false) + "\n"
	path := build(old, user)
	_, found, title, err := scanTranscript(path, testSessionID)
	if err != nil || found || title != nil {
		t.Fatalf("record before the window was read: found %v title %+v err %v", found, title, err)
	}
	path = build(old, meta("custom-title", "customTitle", "New")+user+transcriptAssistantLine("2026-10-12T02:03:00Z", "new", "main", false)+"\n")
	record, found, title, err := scanTranscript(path, testSessionID)
	if err != nil || !found || record.Message.Model != "new" || title == nil || title.Text != "New" {
		t.Fatalf("tail records = %+v %v %+v %v", record.Message, found, title, err)
	}
	// A record that straddles the window's start is partial and is skipped.
	straddle := transcriptAssistantLine("2026-10-12T02:01:00Z", "straddle", "main", false)
	padded := strings.Replace(straddle, `"cwd":"/work"`, `"cwd":"/work","pad":"`+strings.Repeat("y", 2000)+`"`, 1) + "\n"
	path = filepath.Join(t.TempDir(), "session.jsonl")
	body := padded + strings.Repeat(filler, (transcriptTailWindow-len(padded)/2)/len(filler))
	info := int64(len(body)) - transcriptTailWindow
	if info <= 0 || info >= int64(len(padded)) {
		t.Fatalf("test layout: window starts at %d of a %d-byte record", info, len(padded))
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if record, found, _, err := scanTranscript(path, testSessionID); err != nil || found {
		t.Fatalf("partial first line parsed: %+v %v %v", record.Message, found, err)
	}
}

// transcriptWithWindowAt builds a transcript whose tail window starts shift
// bytes after the first byte of the record "first" (so 0 is exactly that
// line's start). A record "before" precedes it and is never in the window.
func transcriptWithWindowAt(t *testing.T, shift int) string {
	t.Helper()
	before := transcriptAssistantLine("2026-10-12T02:00:00Z", "before", "main", false) + "\n"
	first := transcriptAssistantLine("2026-10-12T02:01:00Z", "first", "main", false) + "\n"
	user := `{"type":"user","uuid":"u1","sessionId":"` + testSessionID + `"}` + "\n"
	filler := `{"type":"user","uuid":"f","message":{"content":"` + strings.Repeat("x", 1000) + `"}}` + "\n"
	// Bytes from the window's start to the end of the file.
	inWindow := transcriptTailWindow
	tailBytes := inWindow - (len(first) - shift)
	body := before + first
	for tailBytes > len(filler)+len(user)+64 {
		body += filler
		tailBytes -= len(filler)
	}
	body += user
	tailBytes -= len(user)
	pad := `{"type":"user","uuid":"p","pad":"` + strings.Repeat("y", max(0, tailBytes-len(`{"type":"user","uuid":"p","pad":""}`)-1)) + `"}` + "\n"
	if len(pad) != tailBytes {
		t.Fatalf("test layout: pad %d bytes, want %d", len(pad), tailBytes)
	}
	body += pad
	if got := len(body) - transcriptTailWindow; got != len(before)+shift {
		t.Fatalf("test layout: window starts at %d, want %d", got, len(before)+shift)
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The line that starts exactly where the window starts is whole and is read; a
// line the window cuts is partial and is not, while the valid record after it
// still is (R-2).
func TestTranscriptWindowStartingOnALineBoundaryReadsThatLine(t *testing.T) {
	for _, test := range []struct {
		name  string
		shift int
		want  string
	}{
		{"window starts on the newline before the line", -1, "first"},
		{"window starts exactly at the line", 0, "first"},
		{"window starts one byte into the line", 1, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			record, found, _, err := scanTranscript(transcriptWithWindowAt(t, test.shift), testSessionID)
			if err != nil {
				t.Fatal(err)
			}
			if test.want == "" && found || test.want != "" && (!found || record.Message.Model != test.want) {
				t.Fatalf("found %v record %+v, want %q", found, record.Message, test.want)
			}
		})
	}
}

func TestTranscriptPartialFirstLineIsSkippedButTheNextValidRecordIsRead(t *testing.T) {
	straddle := strings.Replace(transcriptAssistantLine("2026-10-12T02:01:00Z", "straddle", "main", false), `"cwd":"/work"`, `"cwd":"/work","pad":"`+strings.Repeat("y", 3000)+`"`, 1) + "\n"
	valid := transcriptAssistantLine("2026-10-12T02:02:00Z", "valid", "main", false) + "\n"
	filler := `{"type":"user","uuid":"f","message":{"content":"` + strings.Repeat("x", 1000) + `"}}` + "\n"
	rest := transcriptTailWindow - len(straddle)/2 - len(valid)
	body := straddle + valid + strings.Repeat(filler, rest/len(filler))
	cut := len(body) - transcriptTailWindow
	if cut <= 0 || cut >= len(straddle) {
		t.Fatalf("test layout: window starts at %d of a %d-byte record", cut, len(straddle))
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	record, found, _, err := scanTranscript(path, testSessionID)
	if err != nil || !found || record.Message.Model != "valid" {
		t.Fatalf("record %+v found %v err %v, want the valid in-window record", record.Message, found, err)
	}
}

// The window starts inside a line whose in-window fragment is itself a valid
// assistant record (the line is junk followed by that record). The partial
// line must be skipped, so nothing is found.
func TestTranscriptPartialFirstLineWhoseFragmentIsAValidRecordIsSkipped(t *testing.T) {
	junk := strings.Repeat("y", 3000)
	fragment := transcriptAssistantLine("2026-10-12T02:01:00Z", "straddle", "main", false)
	head := junk + fragment + "\n"
	// One filler line sized so the window starts exactly at the fragment.
	const wrap = `{"type":"user","uuid":"f","message":{"content":""}}` + "\n"
	size := transcriptTailWindow - (len(fragment) + 1)
	pad := size - len(wrap)
	if pad <= 0 {
		t.Fatalf("test layout: window %d too small", transcriptTailWindow)
	}
	body := head + `{"type":"user","uuid":"f","message":{"content":"` + strings.Repeat("x", pad) + `"}}` + "\n"
	if cut := len(body) - transcriptTailWindow; cut != len(junk) {
		t.Fatalf("test layout: window starts at %d, want %d (the fragment)", cut, len(junk))
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if record, found, _, err := scanTranscript(path, testSessionID); err != nil || found {
		t.Fatalf("partial line parsed: %+v %v %v", record.Message, found, err)
	}
}
