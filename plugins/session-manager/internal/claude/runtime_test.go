package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const runtimeSession = "90252046-e2fd-42f8-acb1-8e7c9b99a3a6"

func runtimeController() *Controller {
	return &Controller{deliveries: map[string]*delivery{}, capabilities: map[string]bool{}, notify: make(chan struct{}), done: make(chan struct{})}
}

// feed accepts each recorded line as readLoop does: one envelope decode,
// then accept.
func feed(t *testing.T, controller *Controller, lines ...string) {
	t.Helper()
	for _, line := range lines {
		var event streamEnvelope
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("envelope decode of %s: %v", line, err)
		}
		if err := controller.accept(event); err != nil {
			t.Fatalf("accept %s: %v", line, err)
		}
	}
}

func recording(t *testing.T, name string) []string {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var lines []string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), maximumLine)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines
}

func usedOf(r Runtime) int64 {
	if r.Context == nil {
		return -1
	}
	return r.Context.UsedTokens
}

// Recorded Claude Code 2.1.288 streams (model-free, AT-26 evidence 3496ab3):
// the last root call's input plus cache tokens, its model's window, the
// cumulative cost and the harness version. Unknown fields are ignored.
func TestRuntimeFromRecordedStreams(t *testing.T) {
	controller := runtimeController()
	feed(t, controller, recording(t, "runtime-turns.jsonl")...)
	got := controller.Runtime()
	if got.Harness == nil || got.Harness.Value != "2.1.288" || got.Model == nil || got.Model.Value != "claude-haiku-4-5-20251001" {
		t.Fatalf("harness/model = %+v / %+v", got.Harness, got.Model)
	}
	// Call 4 of the fake API: 401 + 4002 + 40003.
	if got.Context == nil || got.Context.UsedTokens != 44406 || got.Context.WindowTokens == nil || *got.Context.WindowTokens != 200000 ||
		got.Context.Model != "claude-haiku-4-5-20251001" {
		t.Fatalf("context = %+v", got.Context)
	}
	if got.Cost == nil || got.Cost.USD != 0.024095199999999997 {
		t.Fatalf("cost = %+v", got.Cost)
	}
	// An exact resume is a new native process: its controller starts empty
	// and reports what the resumed stream says, the cost continuing.
	resumed := runtimeController()
	if empty := resumed.Runtime(); empty.Harness != nil || empty.Model != nil || empty.Context != nil || empty.Cost != nil {
		t.Fatalf("a new controller is not empty: %+v", empty)
	}
	feed(t, resumed, recording(t, "runtime-resume.jsonl")...)
	if got := resumed.Runtime(); usedOf(got) != 66606 || got.Cost == nil || got.Cost.USD != 0.0505428 {
		t.Fatalf("resumed = %+v / %+v", got.Context, got.Cost)
	}
}

// A child frame (a subagent, here on another model) never changes the
// root sample; the window comes from the root model's modelUsage entry.
func TestRuntimeIgnoresChildFrames(t *testing.T) {
	controller := runtimeController()
	for _, line := range recording(t, "runtime-root-and-child.jsonl") {
		before := controller.Runtime()
		feed(t, controller, line)
		var frame struct {
			Type   string          `json:"type"`
			Parent json.RawMessage `json:"parent_tool_use_id"`
		}
		_ = json.Unmarshal([]byte(line), &frame)
		if frame.Type == "assistant" && string(frame.Parent) != "null" {
			after := controller.Runtime()
			if usedOf(after) != usedOf(before) || after.Model.Value != before.Model.Value {
				t.Fatalf("a child frame changed the sample: %+v -> %+v", before.Context, after.Context)
			}
		}
	}
	got := controller.Runtime()
	// The last root call: 501 + 5002 + 50003, on haiku, window 200000.
	if usedOf(got) != 55506 || got.Context.Model != "claude-haiku-4-5-20251001" || *got.Context.WindowTokens != 200000 || got.Model.Value != "claude-haiku-4-5-20251001" {
		t.Fatalf("context = %+v, model = %+v", got.Context, got.Model)
	}
}

func assistantFrame(parent, model, usage string) string {
	frame := `{"type":"assistant","session_id":"` + runtimeSession + `","message":{"model":` + model + `,"usage":` + usage + `}`
	if parent != "" {
		frame += `,"parent_tool_use_id":` + parent
	}
	return frame + `}`
}

const initFrame = `{"type":"system","subtype":"init","session_id":"` + runtimeSession + `","model":"claude-haiku-4-5-20251001","claude_code_version":"2.1.288"}`
const goodUsage = `{"input_tokens":1,"cache_creation_input_tokens":10,"cache_read_input_tokens":100}`

// parent_tool_use_id has three states: only an explicit null is a root
// frame. A child ID and an absent key record nothing.
func TestRuntimeRootNeedsAnExplicitNullParent(t *testing.T) {
	for name, parent := range map[string]string{"child": `"toolu_1"`, "absent": ``, "number": `7`, "empty string": `""`} {
		controller := runtimeController()
		feed(t, controller, initFrame, assistantFrame(parent, `"claude-haiku-4-5-20251001"`, goodUsage))
		if got := controller.Runtime(); got.Context != nil {
			t.Errorf("%s parent recorded a sample: %+v", name, got.Context)
		}
	}
	controller := runtimeController()
	feed(t, controller, initFrame, assistantFrame(`null`, `"claude-haiku-4-5-20251001"`, goodUsage))
	if got := controller.Runtime(); usedOf(got) != 111 {
		t.Fatalf("root sample = %+v", got.Context)
	}
}

// A root frame without all three input counts, or with any of them
// malformed, changes nothing: the earlier sample keeps its value and time.
func TestRuntimeMissingOrMalformedUsageChangesNothing(t *testing.T) {
	controller := runtimeController()
	feed(t, controller, initFrame, assistantFrame(`null`, `"claude-haiku-4-5-20251001"`, goodUsage))
	kept := controller.Runtime().Context
	for _, usage := range []string{
		`{"input_tokens":1,"cache_creation_input_tokens":10}`,
		`{"input_tokens":-1,"cache_creation_input_tokens":10,"cache_read_input_tokens":100}`,
		`{"input_tokens":"1","cache_creation_input_tokens":10,"cache_read_input_tokens":100}`,
		`{"input_tokens":1.5,"cache_creation_input_tokens":10,"cache_read_input_tokens":100}`,
		`{"input_tokens":99999999999999999999,"cache_creation_input_tokens":10,"cache_read_input_tokens":100}`,
		`{"input_tokens":9223372036854775807,"cache_creation_input_tokens":1,"cache_read_input_tokens":0}`,
		`null`, `[]`, `"usage"`,
	} {
		feed(t, controller, assistantFrame(`null`, `"claude-haiku-4-5-20251001"`, usage))
		if got := controller.Runtime().Context; got == nil || *got != *kept {
			t.Fatalf("usage %s changed the sample: %+v", usage, got)
		}
	}
	for _, model := range []string{`null`, `7`, `""`, `"` + strings.Repeat("m", maximumRuntimeModel+1) + `"`} {
		feed(t, controller, assistantFrame(`null`, model, goodUsage))
		if got := controller.Runtime().Context; *got != *kept {
			t.Fatalf("model %s changed the sample: %+v", model, got)
		}
	}
}

func resultFrame(cost, modelUsage string) string {
	return `{"type":"result","subtype":"success","terminal_reason":"completed","session_id":"` + runtimeSession +
		`","total_cost_usd":` + cost + `,"modelUsage":` + modelUsage + `}`
}

// A window joins only the current sample's model; a sample on another
// model clears it until a matching result.
func TestRuntimeWindowJoinsOnlyTheSampleModel(t *testing.T) {
	controller := runtimeController()
	both := `{"claude-haiku-4-5-20251001":{"contextWindow":200000},"claude-sonnet-5-5":{"contextWindow":1000000}}`
	feed(t, controller, initFrame, assistantFrame(`null`, `"claude-haiku-4-5-20251001"`, goodUsage), resultFrame(`0.5`, both))
	if got := controller.Runtime().Context; got.WindowTokens == nil || *got.WindowTokens != 200000 {
		t.Fatalf("haiku window = %+v", got)
	}
	feed(t, controller, assistantFrame(`null`, `"claude-sonnet-5-5"`, goodUsage))
	if got := controller.Runtime(); got.Context.WindowTokens != nil || got.Context.Model != "claude-sonnet-5-5" || got.Model.Value != "claude-sonnet-5-5" {
		t.Fatalf("a model change kept the other model's window: %+v", got.Context)
	}
	// A result naming only another model gives no window.
	feed(t, controller, resultFrame(`0.6`, `{"claude-haiku-4-5-20251001":{"contextWindow":200000}}`))
	if got := controller.Runtime().Context; got.WindowTokens != nil {
		t.Fatalf("window from another model: %+v", got)
	}
	// That result consumed the sample; the window joins the next fresh one.
	feed(t, controller, resultFrame(`0.65`, both))
	if got := controller.Runtime().Context; got.WindowTokens != nil {
		t.Fatalf("a result without a fresh sample joined a window: %+v", got)
	}
	feed(t, controller, assistantFrame(`null`, `"claude-sonnet-5-5"`, goodUsage), resultFrame(`0.7`, both))
	if got := controller.Runtime(); got.Context.WindowTokens == nil || *got.Context.WindowTokens != 1000000 || got.Cost.USD != 0.7 {
		t.Fatalf("sonnet window = %+v, cost = %+v", got.Context, got.Cost)
	}
}

// A result with no root sample yet updates the cost only; both result
// paths (a native turn and an identified delivery) are observed.
func TestRuntimeResultPaths(t *testing.T) {
	controller := runtimeController()
	feed(t, controller, initFrame, resultFrame(`0.25`, `{"claude-haiku-4-5-20251001":{"contextWindow":200000}}`))
	if got := controller.Runtime(); got.Context != nil || got.Cost == nil || got.Cost.USD != 0.25 {
		t.Fatalf("cost-only result = %+v / %+v", got.Context, got.Cost)
	}
	const message = "33333333-3333-4333-8333-333333333333"
	controller.mu.Lock()
	controller.deliveries[message] = &delivery{queued: true}
	controller.mu.Unlock()
	identified := `{"type":"result","subtype":"success","terminal_reason":"completed","session_id":"` + runtimeSession +
		`","user_message_uuid":"` + message + `","total_cost_usd":0.75,"modelUsage":{"claude-haiku-4-5-20251001":{"contextWindow":200000}}}`
	feed(t, controller, assistantFrame(`null`, `"claude-haiku-4-5-20251001"`, goodUsage), identified)
	if got := controller.Runtime(); got.Cost.USD != 0.75 || *got.Context.WindowTokens != 200000 {
		t.Fatalf("identified result = %+v / %+v", got.Context, got.Cost)
	}
}

// A wrong JSON type, an overflowing number or an oversized value in any
// telemetry field leaves the stream running and records nothing for that
// item; the other items still record.
func TestRuntimeMalformedTelemetryKeepsTheStream(t *testing.T) {
	long := `"` + strings.Repeat("x", maximumRuntimeVersion+1) + `"`
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"` + runtimeSession + `","model":{"id":1},"claude_code_version":` + long + `}`,
		`{"type":"assistant","session_id":"` + runtimeSession + `","parent_tool_use_id":{"x":1},"message":{"model":"m","usage":` + goodUsage + `}}`,
		`{"type":"assistant","session_id":"` + runtimeSession + `","parent_tool_use_id":null,"message":"not an object"}`,
		`{"type":"result","subtype":"success","terminal_reason":"completed","session_id":"` + runtimeSession + `","total_cost_usd":1e999,"modelUsage":"x"}`,
		`{"type":"result","subtype":"success","terminal_reason":"completed","session_id":"` + runtimeSession + `","total_cost_usd":-1,"modelUsage":[1]}`,
		`{"type":"result","subtype":"success","terminal_reason":"completed","session_id":"` + runtimeSession + `","total_cost_usd":"0.5","modelUsage":{"m":{"contextWindow":1e99}}}`,
	}
	controller := runtimeController()
	controller.readLoop(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	controller.mu.Lock()
	terminal := controller.terminalErr
	controller.mu.Unlock()
	var failure *ControllerError
	if errors.As(terminal, &failure) {
		t.Fatalf("malformed telemetry ended the stream: %v", terminal)
	}
	if got := controller.Runtime(); got.Harness != nil || got.Model != nil || got.Context != nil || got.Cost != nil {
		t.Fatalf("malformed telemetry recorded: %+v", got)
	}
}

// An assistant frame from another session is a protocol violation, as for
// every other identified frame.
func TestRuntimeRefusesAnotherSessionsAssistantFrame(t *testing.T) {
	controller := runtimeController()
	feed(t, controller, initFrame)
	var event streamEnvelope
	other := strings.Replace(assistantFrame(`null`, `"m"`, goodUsage), runtimeSession, "44444444-4444-4444-8444-444444444444", 1)
	if err := json.Unmarshal([]byte(other), &event); err != nil {
		t.Fatal(err)
	}
	if err := controller.accept(event); err == nil {
		t.Fatal("another session's assistant frame was accepted")
	}
	if got := controller.Runtime(); got.Context != nil {
		t.Fatalf("recorded = %+v", got.Context)
	}
}

// A result without a new root sample since the previous result updates the
// cost only: the old used count keeps its time and is never published as
// current again (Go-Reviewer F1). The turn-2 case: the recorded stream's
// second turn with message.usage removed from both root assistant frames.
func TestRuntimeResultNeverReDatesAnOldSample(t *testing.T) {
	controller := runtimeController()
	lines := recording(t, "runtime-turns.jsonl")
	second := 0
	for index, line := range lines {
		if index > 0 && strings.Contains(line, `"subtype":"init"`) {
			second = index
		}
	}
	if second == 0 {
		t.Fatal("the recording has no second turn")
	}
	feed(t, controller, lines[:second]...)
	first := controller.Runtime().Context
	if first == nil || first.WindowTokens == nil {
		t.Fatalf("turn 1 context = %+v", first)
	}
	for _, line := range lines[second:] {
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatal(err)
		}
		if frame["type"] == "assistant" {
			delete(frame["message"].(map[string]any), "usage")
			stripped, _ := json.Marshal(frame)
			line = string(stripped)
		}
		feed(t, controller, line)
	}
	got := controller.Runtime()
	if got.Context == nil || got.Context.UsedTokens != first.UsedTokens || !got.Context.UsedAt.Equal(first.UsedAt) ||
		got.Context.WindowTokens == nil || *got.Context.WindowTokens != *first.WindowTokens || !got.Context.WindowAt.Equal(first.WindowAt) {
		t.Fatalf("turn 2 re-dated the sample: used at %v window at %v -> used at %v window at %v",
			first.UsedAt, first.WindowAt, got.Context.UsedAt, got.Context.WindowAt)
	}
	if got.Cost == nil || got.Cost.USD != 0.024095199999999997 {
		t.Fatalf("turn 2 cost = %+v", got.Cost)
	}
	// An error turn whose result carries modelUsage but had no assistant
	// frame at all re-dates nothing either.
	feed(t, controller, `{"type":"result","subtype":"error_during_execution","terminal_reason":"error","session_id":"`+runtimeSession+
		`","total_cost_usd":0.03,"modelUsage":{"claude-haiku-4-5-20251001":{"contextWindow":200000}}}`)
	if again := controller.Runtime(); !again.Context.UsedAt.Equal(first.UsedAt) || !again.Context.WindowAt.Equal(first.WindowAt) || again.Cost.USD != 0.03 {
		t.Fatalf("error turn: %+v cost %+v", again.Context, again.Cost)
	}
}

// Bounds are core's rune limits: 128 multibyte runes are accepted, 129 are
// not, so the producer adds no stricter limit of its own.
func TestRuntimeBoundsAreCoreRunes(t *testing.T) {
	controller := runtimeController()
	model := strings.Repeat("é", maximumRuntimeModel)
	feed(t, controller, initFrame, assistantFrame(`null`, `"`+model+`"`, goodUsage))
	if got := controller.Runtime(); got.Model == nil || got.Model.Value != model || len(model) != 2*maximumRuntimeModel {
		t.Fatalf("128 two-byte runes = %+v", got.Model)
	}
	feed(t, controller, assistantFrame(`null`, `"`+model+`é"`, goodUsage))
	if got := controller.Runtime(); got.Model.Value != model {
		t.Fatalf("129 runes were accepted: %+v", got.Model)
	}
	version := strings.Repeat("\u00e9", maximumRuntimeVersion)
	feed(t, controller, `{"type":"system","subtype":"init","session_id":"`+runtimeSession+`","claude_code_version":"`+version+`"}`)
	if got := controller.Runtime(); got.Harness == nil || got.Harness.Value != strings.Repeat("é", maximumRuntimeVersion) {
		t.Fatalf("128-rune version = %+v", got.Harness)
	}
}

// A null or missing number is never read as zero: the cost, each input
// count and the window are each kept unchanged (or stay unknown), and the
// good items in the same frame still record.
func TestRuntimeNullOrMissingNumbersNeverBecomeZero(t *testing.T) {
	missingCost := `{"type":"result","subtype":"success","terminal_reason":"completed","session_id":"` + runtimeSession + `","modelUsage":{}}`
	for _, result := range []string{resultFrame(`null`, `{}`), missingCost} {
		controller := runtimeController()
		feed(t, controller, initFrame, result)
		if got := controller.Runtime(); got.Cost != nil || got.Harness == nil {
			t.Errorf("cost with none before %s = %+v / %+v", result, got.Cost, got.Harness)
		}
		controller = runtimeController()
		feed(t, controller, initFrame, resultFrame(`0.5`, `{}`))
		kept := *controller.Runtime().Cost
		feed(t, controller, result)
		if got := controller.Runtime().Cost; got == nil || *got != kept {
			t.Errorf("cost after 0.5 then %s = %+v, want %+v", result, got, kept)
		}
	}

	controller := runtimeController()
	feed(t, controller, initFrame, assistantFrame(`null`, `"claude-haiku-4-5-20251001"`, goodUsage))
	kept := *controller.Runtime().Context
	for _, field := range []string{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		usage := strings.Replace(`{"input_tokens":2,"cache_creation_input_tokens":20,"cache_read_input_tokens":200}`, `"`+field+`":`, `"`+field+`":null,"x":`, 1)
		feed(t, controller, assistantFrame(`null`, `"claude-haiku-4-5-20251001"`, usage))
		if got := controller.Runtime().Context; got == nil || *got != kept {
			t.Errorf("null %s changed the sample: %+v", field, got)
		}
	}

	for name, window := range map[string]string{"null": `{"claude-haiku-4-5-20251001":{"contextWindow":null}}`, "missing": `{"claude-haiku-4-5-20251001":{}}`, "null entry": `{"claude-haiku-4-5-20251001":null}`} {
		controller := runtimeController()
		feed(t, controller, initFrame, assistantFrame(`null`, `"claude-haiku-4-5-20251001"`, goodUsage), resultFrame(`0.5`, window))
		if got := controller.Runtime(); got.Context == nil || got.Context.WindowTokens != nil || got.Cost == nil || got.Cost.USD != 0.5 {
			t.Errorf("%s window = %+v / %+v", name, got.Context, got.Cost)
		}
	}
}
