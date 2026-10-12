package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/project"
)

func statusLineProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	// No host status line leaks into a test.
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	return root
}

func fullStatusLineInput(root string) string {
	return `{"session_id":"` + testSessionID + `","cwd":"` + root + `","version":"2.1.288",
	"model":{"id":"claude-opus-5-5","display_name":"Opus"},"effort":{"level":"high"},
	"workspace":{"current_dir":"` + root + `/sub","project_dir":"` + root + `"},
	"context_window":{"context_window_size":200000,"used_percentage":12,
	  "current_usage":{"input_tokens":1000,"output_tokens":50,"cache_creation_input_tokens":200,"cache_read_input_tokens":23000}},
	"rate_limits":{"five_hour":{"used_percentage":12.5,"resets_at":1792368000},"seven_day":{"used_percentage":64,"resets_at":1792800000}},
	"cost":{"total_cost_usd":1.25},"worktree":{"name":"w","branch":"feature-x"}}`
}

func runWrapper(t *testing.T, ctx context.Context, inner string, input io.Reader) (string, string, int) {
	t.Helper()
	var output, diagnostics bytes.Buffer
	code := RunStatusLine(ctx, inner, input, &output, &diagnostics)
	return output.String(), diagnostics.String(), code
}

func TestStatusLineMapsTheDocumentedInput(t *testing.T) {
	var input statusLineInput
	if err := json.Unmarshal([]byte(fullStatusLineInput("/p")), &input); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 12, 1, 0, 0, 0, time.UTC)
	patch, err := statusLineRuntime(input, at)
	if err != nil {
		t.Fatal(err)
	}
	if patch.Harness == nil || patch.Harness.ID != "claude" || *patch.Harness.Version != "2.1.288" {
		t.Fatalf("harness = %+v", patch.Harness)
	}
	if patch.Model == nil || patch.Model.ID != "claude-opus-5-5" || patch.Model.Effort == nil || *patch.Model.Effort != "high" {
		t.Fatalf("model = %+v", patch.Model)
	}
	// Input plus both cache counts, as Claude's used_percentage; not output.
	if patch.Context == nil || patch.Context.UsedTokens != 24200 || *patch.Context.WindowTokens != 200000 {
		t.Fatalf("context = %+v", patch.Context)
	}
	if len(patch.Limits) != 2 {
		t.Fatalf("limits = %+v", patch.Limits)
	}
	five, week := patch.Limits[0], patch.Limits[1]
	if five.BucketID != "claude" || five.Slot != "five_hour" || five.Kind != "five_hour" || five.WindowMinutes != 300 || five.UsedPercent != 12.5 ||
		!five.ResetsAt.Equal(time.Unix(1792368000, 0)) {
		t.Fatalf("five-hour window = %+v", five)
	}
	if week.Slot != "seven_day" || week.Kind != "weekly" || week.WindowMinutes != 10080 || week.UsedPercent != 64 {
		t.Fatalf("weekly window = %+v", week)
	}
	if patch.SessionCost == nil || patch.SessionCost.USD != 1.25 || patch.Cwd == nil || patch.Cwd.Path != "/p/sub" ||
		patch.Branch == nil || patch.Branch.Name != "feature-x" {
		t.Fatalf("cost/cwd/branch = %+v %+v %+v", patch.SessionCost, patch.Cwd, patch.Branch)
	}
	if patch.Plan != nil || patch.Credits != nil {
		t.Fatal("plan or credits invented")
	}
	for _, source := range []string{patch.Harness.Source, patch.Model.Source, patch.Context.Source, five.Source, patch.Cwd.Source} {
		if source != "claude.statusline" {
			t.Fatalf("source = %q", source)
		}
	}
}

// Missing items are omitted, never cleared; one invalid item is dropped
// alone; no effort means a null effort.
func TestStatusLineSparseAndInvalidItems(t *testing.T) {
	input := statusLineInput{}
	raw := `{"session_id":"` + testSessionID + `","model":{"id":"m"},"context_window":{"context_window_size":200000,"current_usage":null},
	"rate_limits":{"five_hour":{"used_percentage":130,"resets_at":1},"seven_day":{"used_percentage":5}}}`
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		t.Fatal(err)
	}
	patch, err := statusLineRuntime(input, time.Now().UTC())
	if err == nil {
		t.Fatal("an out-of-range window was not reported")
	}
	if patch.Model == nil || patch.Model.Effort != nil || patch.Context != nil || patch.Harness != nil || patch.Cwd != nil {
		t.Fatalf("patch = %+v", patch)
	}
	if len(patch.Limits) != 1 || patch.Limits[0].Slot != "seven_day" || patch.Limits[0].ResetsAt != nil {
		t.Fatalf("limits = %+v", patch.Limits)
	}
}

func TestStatusLineRecordsThenRunsTheInnerCommand(t *testing.T) {
	root := statusLineProject(t)
	input := fullStatusLineInput(root)
	inner := `cat > "` + root + `/seen"; printf 'line\n'; printf 'warn' >&2; exit 3`
	output, diagnostics, code := runWrapper(t, context.Background(), inner, strings.NewReader(input))
	if output != "line\n" || diagnostics != "warn" || code != 3 {
		t.Fatalf("output %q diagnostics %q code %d", output, diagnostics, code)
	}
	if seen, _ := os.ReadFile(filepath.Join(root, "seen")); string(seen) != input {
		t.Fatalf("inner stdin = %q", seen)
	}
	patch, found, err := readRuntimeRecord(root, testSessionID)
	if err != nil || !found || patch.Model == nil || len(patch.Limits) != 2 {
		t.Fatalf("record = %+v %v %v", patch, found, err)
	}
}

// The recording bound never truncates what the user's command receives.
func TestStatusLineOversizedInputPassesThroughWhole(t *testing.T) {
	root := statusLineProject(t)
	input := `{"session_id":"` + testSessionID + `","cwd":"` + root + `","model":{"id":"m"},"pad":"` + strings.Repeat("x", maxStatusLineInputBytes) + `"}`
	output, _, code := runWrapper(t, context.Background(), `cat`, strings.NewReader(input))
	if code != 0 || output != input {
		t.Fatalf("code %d, passthrough %d of %d bytes", code, len(output), len(input))
	}
	if _, found, _ := readRuntimeRecord(root, testSessionID); found {
		t.Fatal("an oversized input was recorded")
	}
}

func TestStatusLineMalformedInputStillRuns(t *testing.T) {
	root := statusLineProject(t)
	output, _, code := runWrapper(t, context.Background(), `cat`, strings.NewReader(`not json`))
	if code != 0 || output != "not json" {
		t.Fatalf("code %d output %q", code, output)
	}
	if entries, _ := os.ReadDir(eventRecordDirectory(root)); len(entries) != 0 {
		t.Fatalf("malformed input recorded %v", entries)
	}
}

// Without --then the user-scope command of the active Claude profile runs;
// an owned wrapper there is never run; with none, nothing is printed.
func TestStatusLineUserScopeFollowsTheClaudeProfile(t *testing.T) {
	root := statusLineProject(t)
	profile := func(command string) string {
		directory := t.TempDir()
		settings, _ := json.Marshal(map[string]any{"statusLine": map[string]any{"type": "command", "command": command}})
		if err := os.WriteFile(filepath.Join(directory, "settings.json"), settings, 0o600); err != nil {
			t.Fatal(err)
		}
		return directory
	}
	input := fullStatusLineInput(root)
	for _, test := range []struct {
		profile, want string
	}{
		{profile("printf one"), "one"},
		{profile("printf two"), "two"},
		{profile(statusLineCommand("/usr/bin/teamup", "")), ""},
		{t.TempDir(), ""},
	} {
		t.Setenv("CLAUDE_CONFIG_DIR", test.profile)
		if output, _, code := runWrapper(t, context.Background(), "", strings.NewReader(input)); output != test.want || code != 0 {
			t.Fatalf("profile %s: output %q code %d, want %q", test.profile, output, code, test.want)
		}
	}
}

// A held record lock skips the observation and never delays the line.
func TestStatusLineHeldLockSkipsRecording(t *testing.T) {
	root := statusLineProject(t)
	if err := os.MkdirAll(eventRecordDirectory(root), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(eventRecordDirectory(root), testSessionID+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		output, _, _ := runWrapper(t, context.Background(), `printf ok`, strings.NewReader(fullStatusLineInput(root)))
		done <- output
	}()
	select {
	case output := <-done:
		if output != "ok" {
			t.Fatalf("output %q", output)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a held lock delayed the status line")
	}
	if _, found, _ := readRuntimeRecord(root, testSessionID); found {
		t.Fatal("recorded while the lock was held")
	}
}

// Cancelling the wrapper kills the inner command's whole process group.
func TestStatusLineCancellationLeavesNoInnerProcess(t *testing.T) {
	root := statusLineProject(t)
	pids := filepath.Join(root, "pids")
	inner := `sleep 30 & echo $$ $! > "` + pids + `"; wait`
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runWrapper(t, ctx, inner, strings.NewReader(fullStatusLineInput(root)))
		close(done)
	}()
	var fields []string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(fields) < 2 {
		data, _ := os.ReadFile(pids)
		fields = strings.Fields(string(data))
		time.Sleep(10 * time.Millisecond)
	}
	if len(fields) < 2 {
		t.Fatal("inner command did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("wrapper did not return after cancellation")
	}
	for _, field := range fields {
		pid, _ := strconv.Atoi(field)
		deadline := time.Now().Add(5 * time.Second)
		for alive(pid) {
			if time.Now().After(deadline) {
				t.Fatalf("inner process %d outlived the wrapper", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// alive reports a running (not zombie) process.
func alive(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	return len(fields) > 0 && fields[0] != "Z"
}

// Items merge strictly later per item; SessionStart's model is superseded
// by a later status line, and a sparse later run keeps earlier items.
func TestRuntimeRecordMergesPerItem(t *testing.T) {
	root := statusLineProject(t)
	start := `{"session_id":"` + testSessionID + `","hook_event_name":"SessionStart","source":"startup","cwd":"` + root + `","model":"claude-haiku-5-5"}`
	if err := RunSessionContext(strings.NewReader(start), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	patch, _, err := readRuntimeRecord(root, testSessionID)
	if err != nil || patch.Model == nil || patch.Model.ID != "claude-haiku-5-5" || patch.Model.Source != "claude.hook.session_start" {
		t.Fatalf("SessionStart record = %+v %v", patch.Model, err)
	}
	runWrapper(t, context.Background(), "", strings.NewReader(fullStatusLineInput(root)))
	first, _, _ := readRuntimeRecord(root, testSessionID)
	if first.Model.ID != "claude-opus-5-5" || first.Context == nil {
		t.Fatalf("status line record = %+v", first)
	}
	sparse := `{"session_id":"` + testSessionID + `","cwd":"` + root + `","model":{"id":"claude-sonnet-5-5"}}`
	runWrapper(t, context.Background(), "", strings.NewReader(sparse))
	second, _, _ := readRuntimeRecord(root, testSessionID)
	if second.Model.ID != "claude-sonnet-5-5" || second.Context == nil || !second.Context.ObservedAt.Equal(first.Context.ObservedAt) || len(second.Limits) != 2 {
		t.Fatalf("sparse run = %+v", second)
	}
	older := connectorchat.RuntimePatch{Model: &connectorchat.RuntimeModel{ID: "old", ObservedAt: first.Model.ObservedAt, Source: "claude.statusline"}}
	if err := writeRuntimeRecord(root, testSessionID, older, true); err != nil {
		t.Fatal(err)
	}
	if third, _, _ := readRuntimeRecord(root, testSessionID); third.Model.ID != "claude-sonnet-5-5" {
		t.Fatalf("an older item replaced a newer one: %+v", third.Model)
	}
}

// runtimeRoom records the runtime patches a connector publishes.
type runtimeRoom struct {
	*deliveryRoom
	patches chan connectorchat.RuntimePatch
}

func (room *runtimeRoom) UpdateRuntime(_ context.Context, patch connectorchat.RuntimePatch) error {
	room.patches <- patch
	return nil
}

// The connector's follower publishes the session's runtime record.
func TestConnectorFollowsTheRuntimeRecord(t *testing.T) {
	root := statusLineProject(t)
	room := &runtimeRoom{deliveryRoom: newDeliveryRoomFor(testSessionID, "mem_claude"), patches: make(chan connectorchat.RuntimePatch, 64)}
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer connector.Close(context.Background())
	connector.mu.Lock()
	connector.room = room
	connector.mu.Unlock()
	runWrapper(t, context.Background(), "", strings.NewReader(fullStatusLineInput(root)))
	connector.followEventRecord(root)
	select {
	case patch := <-room.patches:
		if patch.Model == nil || patch.Model.ID != "claude-opus-5-5" || len(patch.Limits) != 2 || patch.Context == nil {
			t.Fatalf("published = %+v", patch)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runtime record was not published")
	}
}

// Cancellation returns even while Claude's input stays open: during the
// first read, and while the rest is still being copied to the inner command.
func TestStatusLineCancellationWithOpenInput(t *testing.T) {
	root := statusLineProject(t)
	t.Run("before the input ends", func(t *testing.T) {
		reader, writer := io.Pipe()
		defer writer.Close()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		go func() {
			_, _, code := runWrapper(t, ctx, `cat`, reader)
			done <- code
		}()
		if _, err := writer.Write([]byte(`{"session_id":`)); err != nil {
			t.Fatal(err)
		}
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("cancellation waited for the input to end")
		}
	})
	t.Run("while copying past the bound", func(t *testing.T) {
		reader, writer := io.Pipe()
		defer writer.Close()
		started := filepath.Join(root, "started")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan int, 1)
		go func() {
			_, _, code := runWrapper(t, ctx, `touch "`+started+`"; cat > /dev/null`, reader)
			done <- code
		}()
		go func() { _, _ = writer.Write(bytes.Repeat([]byte("x"), maxStatusLineInputBytes+2)) }()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(started); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("inner command did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("cancellation waited for the input copy")
		}
	})
}
