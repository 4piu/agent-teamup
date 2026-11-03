package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const scriptedSession = "90252046-e2fd-42f8-acb1-8e7c9b99a3a6"

// scriptedClaude is a controller on pipes: the test reads each frame the
// controller writes and answers with stream lines, as Claude would.
type scriptedClaude struct {
	*Controller
	sent    chan map[string]any
	answers io.WriteCloser
	input   *gatedWriter
}

// gatedWriter is the controller's stdin. While closed by pause, a write
// blocks before any byte reaches Claude, as on a full pipe.
type gatedWriter struct {
	gate sync.Mutex
	open chan struct{}
	to   io.Writer
}

func (w *gatedWriter) Write(data []byte) (int, error) {
	w.gate.Lock()
	open := w.open
	w.gate.Unlock()
	<-open
	return w.to.Write(data)
}

func (w *gatedWriter) Close() error { return nil }

// newScriptedClaude starts a controller whose session is initialized and
// idle.
func newScriptedClaude(t *testing.T) *scriptedClaude {
	t.Helper()
	scripted := newUnstartedClaude(t)
	scripted.answer(t, `{"type":"system","subtype":"init","session_id":"`+scriptedSession+`","model":"claude-haiku-4-5-20251001"}`)
	waitFor(t, func() bool { return scripted.Activity() == ActivityIdle })
	return scripted
}

// newUnstartedClaude starts a controller on pipes before Claude has announced
// any session, as a model-free probe or a new worker's process is.
func newUnstartedClaude(t *testing.T) *scriptedClaude {
	t.Helper()
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	input := &gatedWriter{open: make(chan struct{}), to: inputWriter}
	close(input.open)
	controller := &Controller{
		stdin: input, deliveries: make(map[string]*delivery), controls: make(map[string]chan controlOutcome),
		capabilities: make(map[string]bool), notify: make(chan struct{}), done: make(chan struct{}), closeGrace: time.Second,
	}
	scripted := &scriptedClaude{Controller: controller, sent: make(chan map[string]any, 16), answers: outputWriter, input: input}
	go controller.readLoop(outputReader)
	go func() {
		scanner := bufio.NewScanner(inputReader)
		scanner.Buffer(make([]byte, 4096), maximumLine)
		for scanner.Scan() {
			var frame map[string]any
			if json.Unmarshal(scanner.Bytes(), &frame) == nil {
				scripted.sent <- frame
			}
		}
	}()
	t.Cleanup(func() {
		_ = outputWriter.Close()
		_ = inputReader.Close()
	})
	return scripted
}

// pause holds every later write of the controller until resume.
func (s *scriptedClaude) pause() {
	s.input.gate.Lock()
	s.input.open = make(chan struct{})
	s.input.gate.Unlock()
}

func (s *scriptedClaude) resume() {
	s.input.gate.Lock()
	close(s.input.open)
	s.input.gate.Unlock()
}

func (s *scriptedClaude) answer(t *testing.T, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if _, err := s.answers.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
}

// next returns the next control request the controller wrote, with its ID.
func (s *scriptedClaude) next(t *testing.T) (string, map[string]any) {
	t.Helper()
	select {
	case frame := <-s.sent:
		request, _ := frame["request"].(map[string]any)
		id, _ := frame["request_id"].(string)
		if frame["type"] != "control_request" || id == "" {
			t.Fatalf("unexpected frame %v", frame)
		}
		return id, request
	case <-time.After(5 * time.Second):
		t.Fatal("no control request was written")
		return "", nil
	}
}

func (s *scriptedClaude) none(t *testing.T) {
	t.Helper()
	select {
	case frame := <-s.sent:
		t.Fatalf("unexpected frame %v", frame)
	case <-time.After(100 * time.Millisecond):
	}
}

func success(id, response string) string {
	return `{"type":"control_response","response":{"subtype":"success","request_id":"` + id + `","response":` + response + `}}`
}

// Recorded answers (E/in-session-switch/stream-switch.jsonl): set_model's
// empty success, get_settings' applied pair, and catalog_unknown.
const (
	recordedSettingsSonnet = `{"effective":{},"sources":[],"applied":{"model":"claude-sonnet-5-5","effort":"low","advisor":null,"ultracode":false,"ultracodeRequested":false,"ultracodeAvailable":true}}`
	recordedSettingsHaiku  = `{"effective":{},"sources":[],"applied":{"model":"claude-haiku-4-5-20251001","effort":null,"advisor":null,"ultracode":false,"ultracodeRequested":false,"ultracodeAvailable":false}}`
)

func emptySuccess(id string) string {
	return `{"type":"control_response","response":{"subtype":"success","request_id":"` + id + `"}}`
}

func catalogUnknown(id string) string {
	return `{"type":"control_response","response":{"subtype":"error","request_id":"` + id + `","error":"Model 'claude-nonexistent-9' not found","error_code":"catalog_unknown"}}`
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}

type setResult struct {
	applied AppliedSettings
	err     error
}

func startSetModel(ctx context.Context, s *scriptedClaude, model string) chan setResult {
	done := make(chan setResult, 1)
	go func() {
		applied, err := s.SetModel(ctx, model)
		done <- setResult{applied, err}
	}()
	return done
}

// A switch writes set_model once, then reads the applied settings back
// with a fresh request; the readback is returned for the session that
// answered. No initialize request is needed.
func TestSetModelWritesOnceAndReadsBack(t *testing.T) {
	s := newScriptedClaude(t)
	done := startSetModel(testContext(t), s, "claude-sonnet-5-5")
	setID, request := s.next(t)
	if request["subtype"] != "set_model" || request["model"] != "claude-sonnet-5-5" || len(request) != 2 {
		t.Fatalf("set_model request=%v", request)
	}
	s.answer(t, `{"type":"user","message":{"role":"user","content":"<local-command-stdout>Set model to `+"`claude-sonnet-5-5`"+`</local-command-stdout>"},"session_id":"`+scriptedSession+`"}`, emptySuccess(setID))
	readID, read := s.next(t)
	if read["subtype"] != "get_settings" || readID == setID {
		t.Fatalf("readback request=%v id=%s", read, readID)
	}
	s.answer(t, success(readID, recordedSettingsSonnet))
	result := <-done
	if result.err != nil || result.applied.SessionID != scriptedSession || result.applied.Model == nil || *result.applied.Model != "claude-sonnet-5-5" ||
		result.applied.Effort == nil || *result.applied.Effort != "low" || result.applied.ObservedAt.IsZero() {
		t.Fatalf("result=%+v", result)
	}
	s.none(t)
}

// Claude's error answer carries its code, and the controller reads the
// applied settings after it for the caller to judge.
func TestSetModelRefusalCarriesCodeAndReadback(t *testing.T) {
	s := newScriptedClaude(t)
	done := startSetModel(testContext(t), s, "claude-nonexistent-9")
	setID, _ := s.next(t)
	s.answer(t, catalogUnknown(setID))
	readID, _ := s.next(t)
	s.answer(t, success(readID, recordedSettingsHaiku))
	result := <-done
	var refusal *ModelRefusal
	native, ok := AsControllerError(result.err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect || !errors.As(result.err, &refusal) || refusal.Code != "catalog_unknown" ||
		refusal.Message != "Model 'claude-nonexistent-9' not found" || refusal.Applied == nil || *refusal.Applied.Model != "claude-haiku-4-5-20251001" {
		t.Fatalf("result=%+v refusal=%+v", result, refusal)
	}
}

// A delivery Submit has registered but not yet written makes the session
// not idle: the switch is refused before any native input.
func TestSetModelRefusesARegisteredButUnwrittenSubmit(t *testing.T) {
	s := newScriptedClaude(t)
	s.pause()
	submitted := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		_, err := s.Submit(ctx, "11111111-1111-4111-8111-111111111111", "prompt")
		submitted <- err
	}()
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.deliveries) == 1
	})
	// Without the idle check, SetModel would block writing behind the held
	// prompt; fail within a bound instead of hanging the run.
	done := startSetModel(testContext(t), s, "claude-sonnet-5-5")
	var result setResult
	select {
	case result = <-done:
	case <-time.After(2 * time.Second):
		s.resume()
		t.Fatal("set_model was admitted while a delivery was registered")
	}
	native, ok := AsControllerError(result.err)
	if !ok || !native.DefiniteNoEffect || !errors.Is(result.err, ErrNotIdle) {
		t.Fatalf("set_model while a delivery is registered: %v", result.err)
	}
	s.resume()
	frame := <-s.sent
	if frame["type"] != "user" {
		t.Fatalf("the submitted prompt was not written first: %v", frame)
	}
	s.none(t)
	<-submitted
}

// A turn Claude started itself also makes the session not idle.
func TestSetModelRefusesWhileClaudeRunsItsOwnTurn(t *testing.T) {
	s := newScriptedClaude(t)
	s.answer(t, `{"type":"system","subtype":"init","session_id":"`+scriptedSession+`"}`)
	waitFor(t, func() bool { return s.Activity() == ActivityBusy })
	if _, err := s.SetModel(testContext(t), "claude-sonnet-5-5"); !errors.Is(err, ErrNotIdle) {
		t.Fatalf("set_model during a native turn: %v", err)
	}
	s.none(t)
}

// While the switch and its readback run, Submit refuses before registering
// or writing; once the switch ends, input is admitted again.
func TestSubmitIsRefusedDuringTheSwitchAndAdmittedAfter(t *testing.T) {
	s := newScriptedClaude(t)
	done := startSetModel(testContext(t), s, "claude-sonnet-5-5")
	setID, _ := s.next(t)
	_, err := s.Submit(testContext(t), "11111111-1111-4111-8111-111111111111", "prompt")
	native, ok := AsControllerError(err)
	if !ok || !native.DefiniteNoEffect {
		t.Fatalf("submit during the switch: %v", err)
	}
	s.mu.Lock()
	registered := len(s.deliveries)
	s.mu.Unlock()
	if registered != 0 {
		t.Fatal("a refused submit registered a delivery")
	}
	s.answer(t, emptySuccess(setID))
	readID, _ := s.next(t)
	if _, err = s.Submit(testContext(t), "22222222-2222-4222-8222-222222222222", "prompt"); err == nil {
		t.Fatal("submit during the readback was admitted")
	}
	s.answer(t, success(readID, recordedSettingsSonnet))
	if result := <-done; result.err != nil {
		t.Fatal(result.err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, _ = s.Submit(ctx, "33333333-3333-4333-8333-333333333333", "prompt")
	if frame := <-s.sent; frame["type"] != "user" {
		t.Fatalf("submit after the switch was not written: %v", frame)
	}
}

// Every way the switch ends releases the guard: a cancelled wait, a lost
// stream answer and Claude's own refusal.
func TestSetModelReleasesTheGuardOnEveryEnd(t *testing.T) {
	t.Run("cancelled", func(t *testing.T) {
		s := newScriptedClaude(t)
		ctx, cancel := context.WithCancel(context.Background())
		done := startSetModel(ctx, s, "claude-sonnet-5-5")
		s.next(t)
		cancel()
		result := <-done
		if native, ok := AsControllerError(result.err); !ok || !native.OutcomeUnknown {
			t.Fatalf("cancelled after the write: %v", result.err)
		}
		s.mu.Lock()
		configuring, failed := s.configuring, s.terminalErr
		s.mu.Unlock()
		if configuring || failed != nil {
			t.Fatalf("after a cancelled answer wait: guard=%v stream failure=%v (the process must stay)", configuring, failed)
		}
	})
	t.Run("refused", func(t *testing.T) {
		s := newScriptedClaude(t)
		done := startSetModel(testContext(t), s, "claude-nonexistent-9")
		setID, _ := s.next(t)
		s.answer(t, catalogUnknown(setID))
		readID, _ := s.next(t)
		s.answer(t, success(readID, recordedSettingsHaiku))
		<-done
		s.mu.Lock()
		configuring := s.configuring
		s.mu.Unlock()
		if configuring {
			t.Fatal("the guard was left set")
		}
	})
}

// A stream that ends after the write, even after Claude started a turn of
// its own, is outcome-unknown, never a definite no-effect, and set_model is
// written once.
func TestSetModelLossAfterTheWriteIsUnknown(t *testing.T) {
	s := newScriptedClaude(t)
	done := startSetModel(testContext(t), s, "claude-sonnet-5-5")
	s.next(t)
	s.answer(t, `{"type":"system","subtype":"init","session_id":"`+scriptedSession+`"}`)
	_ = s.answers.Close()
	result := <-done
	native, ok := AsControllerError(result.err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("loss after the write: %v", result.err)
	}
	s.none(t)
}

// Answers correlate by request ID: two reads answered out of order each get
// their own, and a late or duplicate answer is ignored without failing the
// stream.
func TestControlAnswersCorrelateOutOfOrder(t *testing.T) {
	s := newScriptedClaude(t)
	first, second := make(chan setResult, 1), make(chan setResult, 1)
	go func() { applied, err := s.GetAppliedSettings(testContext(t)); first <- setResult{applied, err} }()
	firstID, _ := s.next(t)
	go func() { applied, err := s.GetAppliedSettings(testContext(t)); second <- setResult{applied, err} }()
	secondID, _ := s.next(t)
	s.answer(t, success(secondID, recordedSettingsSonnet), success(firstID, recordedSettingsHaiku), success(firstID, recordedSettingsSonnet))
	one, two := <-first, <-second
	if one.err != nil || two.err != nil || *one.applied.Model != "claude-haiku-4-5-20251001" || *two.applied.Model != "claude-sonnet-5-5" {
		t.Fatalf("first=%+v second=%+v", one, two)
	}
	time.Sleep(20 * time.Millisecond)
	if s.Activity() != ActivityIdle {
		t.Fatal("a duplicate answer failed the stream")
	}
}

// applied.model and applied.effort are each a string or null; a missing
// key, an empty string, another type or a missing applied object is
// malformed, never read as null.
func TestAppliedSettingsNullVersusMalformed(t *testing.T) {
	for name, payload := range map[string]string{
		"null pair": `{"applied":{"model":null,"effort":null}}`,
		"recorded":  recordedSettingsHaiku,
	} {
		applied, err := appliedFrom(controlOutcome{subtype: "success", payload: json.RawMessage(payload)}, scriptedSession)
		if err != nil || applied.Effort != nil || (name == "null pair") != (applied.Model == nil) {
			t.Fatalf("%s: %+v %v", name, applied, err)
		}
	}
	for _, payload := range []string{
		`{"applied":{"effort":null}}`, `{"applied":{"model":null}}`, `{"applied":{"model":"","effort":null}}`,
		`{"applied":{"model":7,"effort":null}}`, `{"applied":null}`, `{"effective":{"model":"x"}}`, ``, `[]`,
	} {
		if _, err := appliedFrom(controlOutcome{subtype: "success", payload: json.RawMessage(payload)}, scriptedSession); err == nil {
			t.Fatalf("malformed %s was accepted", payload)
		}
	}
}

// The recorded list decodes row by row; a row missing a field is refused.
func TestListModelsDecodesRowsAndRefusesMalformedOnes(t *testing.T) {
	s := newScriptedClaude(t)
	type listed struct {
		models []ModelOption
		err    error
	}
	list := func(answer string) listed {
		done := make(chan listed, 1)
		go func() { models, err := s.ListModels(testContext(t)); done <- listed{models, err} }()
		id, _ := s.next(t)
		s.answer(t, success(id, answer))
		return <-done
	}
	got := list(`{"models":[{"value":"default","resolvedModel":"claude-opus-5-5","displayName":"Default (recommended)","description":"d","supportsEffort":true,"supportedEffortLevels":["low","high"]},{"value":"haiku","resolvedModel":"claude-haiku-4-5-20251001","displayName":"Haiku","description":"d"}]}`)
	if got.err != nil || len(got.models) != 2 || !reflect.DeepEqual(got.models[0], ModelOption{Value: "default", ResolvedModel: "claude-opus-5-5", DisplayName: "Default (recommended)", Efforts: []string{"low", "high"}}) {
		t.Fatalf("models=%+v err=%v", got.models, got.err)
	}
	if got = list(`{"models":[{"value":"haiku","displayName":"Haiku"}]}`); got.err == nil {
		t.Fatal("a row without resolvedModel was accepted")
	}
}

// Reading the applied settings never changes the runtime the stream
// reported for actual turns.
func TestAppliedSettingsLeaveTheRuntimeUnchanged(t *testing.T) {
	s := newScriptedClaude(t)
	before := s.Runtime()
	done := make(chan error, 1)
	go func() { _, err := s.GetAppliedSettings(testContext(t)); done <- err }()
	id, _ := s.next(t)
	s.answer(t, success(id, recordedSettingsSonnet))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	after := s.Runtime()
	if before.Model == nil || after.Model == nil || after.Model.Value != before.Model.Value || after.Model.Value != "claude-haiku-4-5-20251001" {
		t.Fatalf("runtime before=%+v after=%+v", before.Model, after.Model)
	}
}

// pipedClaude is a controller whose stdin is a real os.Pipe, as from
// exec.Cmd.StdinPipe, that the test drains only when it chooses, so a write
// blocks as on a native process that stopped reading its input.
type pipedClaude struct {
	*Controller
	input   *os.File
	pipe    *os.File
	answers io.WriteCloser
}

func newPipedClaude(t *testing.T, configure ...func(*Controller)) *pipedClaude {
	t.Helper()
	inputReader, inputWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outputReader, outputWriter := io.Pipe()
	controller := &Controller{
		stdin: inputWriter, deliveries: make(map[string]*delivery), controls: make(map[string]chan controlOutcome),
		capabilities: make(map[string]bool), notify: make(chan struct{}), done: make(chan struct{}), closeGrace: time.Second,
	}
	for _, apply := range configure {
		apply(controller)
	}
	go controller.readLoop(outputReader)
	t.Cleanup(func() {
		_ = outputWriter.Close()
		_ = inputWriter.Close()
		_ = inputReader.Close()
	})
	piped := &pipedClaude{Controller: controller, input: inputReader, pipe: inputWriter, answers: outputWriter}
	if _, err = outputWriter.Write([]byte(`{"type":"system","subtype":"init","session_id":"` + scriptedSession + `"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return controller.Activity() == ActivityIdle })
	return piped
}

// capacity is the pipe's buffer size (F_GETPIPE_SZ). It reads the
// descriptor through SyscallConn: os.File.Fd would switch the pipe to
// blocking mode and disable its write deadline.
func (p *pipedClaude) capacity(t *testing.T) int {
	t.Helper()
	raw, err := p.pipe.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var size uintptr
	var errno syscall.Errno
	if err = raw.Control(func(fd uintptr) { size, _, errno = syscall.Syscall(syscall.SYS_FCNTL, fd, 1032, 0) }); err != nil || errno != 0 {
		t.Fatal(err, errno)
	}
	return int(size)
}

// fill writes filler bytes that fit, leaving free bytes of buffer space.
func (p *pipedClaude) fill(t *testing.T, free int) int {
	t.Helper()
	filler := p.capacity(t) - free
	if count, err := p.pipe.Write(make([]byte, filler)); err != nil || count != filler {
		t.Fatalf("fill: %d %v", count, err)
	}
	return filler
}

// drain reads whatever the pipe holds now, up to its read deadline.
func (p *pipedClaude) drain(t *testing.T) []byte {
	t.Helper()
	var all []byte
	buffer := make([]byte, 1<<16)
	for {
		_ = p.input.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		count, err := p.input.Read(buffer)
		all = append(all, buffer[:count]...)
		if err != nil {
			return all
		}
	}
}

func (p *pipedClaude) state() (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.configuring, p.terminalErr
}

func awaitSet(t *testing.T, done chan setResult, bound time.Duration) setResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-time.After(bound):
		t.Fatalf("SetModel did not return within %v", bound)
		return setResult{}
	}
}

// A switch still waiting for the writer slot when its bound ends writes
// nothing, ever: a definite no-effect, the guard released, the session left
// as it is. When the other writer finishes, no set_model byte follows.
func TestSetModelCancelledWhileWaitingForTheWriterWritesNothing(t *testing.T) {
	p := newPipedClaude(t)
	filler := p.fill(t, 0)
	held := make(chan error, 1)
	go func() { held <- p.write(map[string]any{"type": "keep_alive"}) }()
	waitFor(t, func() bool { return len(p.writerSlot()) == 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	result := awaitSet(t, startSetModel(ctx, &scriptedClaude{Controller: p.Controller}, "claude-sonnet-5-5"), 3*time.Second)
	if native, ok := AsControllerError(result.err); !ok || !native.DefiniteNoEffect {
		t.Fatalf("cancelled while waiting for the writer: %v", result.err)
	}
	if configuring, failed := p.state(); configuring || failed != nil {
		t.Fatalf("guard=%v stream failure=%v (the session must stay)", configuring, failed)
	}
	first := p.drain(t)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	written := append(first, p.drain(t)...)
	if len(written) <= filler || !strings.Contains(string(written[filler:]), "keep_alive") || strings.Contains(string(written), "set_model") {
		t.Fatalf("after the other writer finished: %q", written[min(filler, len(written)):])
	}
}

// A write blocked on a full pipe until the deadline, with no byte written,
// is a definite no-effect that leaves the session usable: the deadline is
// cleared, so a later deadline-free Submit write still succeeds.
func TestSetModelZeroByteDeadlineLeavesTheSessionUsable(t *testing.T) {
	p := newPipedClaude(t)
	filler := p.fill(t, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	result := awaitSet(t, startSetModel(ctx, &scriptedClaude{Controller: p.Controller}, "claude-sonnet-5-5"), 3*time.Second)
	if native, ok := AsControllerError(result.err); !ok || !native.DefiniteNoEffect {
		t.Fatalf("zero-byte deadline: %v", result.err)
	}
	if configuring, failed := p.state(); configuring || failed != nil {
		t.Fatalf("guard=%v stream failure=%v (the session must stay)", configuring, failed)
	}
	if drained := p.drain(t); len(drained) != filler {
		t.Fatalf("drained %d bytes, want only the %d filler bytes", len(drained), filler)
	}
	time.Sleep(50 * time.Millisecond)
	if err := p.write(map[string]any{"type": "user"}); err != nil {
		t.Fatalf("a deadline-free write after the timed control write: %v", err)
	}
	if after := p.drain(t); !strings.Contains(string(after), `"user"`) || strings.Contains(string(after), "set_model") {
		t.Fatalf("after the control write: %q", after)
	}
}

// A frame larger than the room left in the pipe is written in part before
// the deadline: the stream is failed (the only case that ends the process),
// the switch is unknown, and nothing more is written.
func TestSetModelPartialFrameFailsTheStream(t *testing.T) {
	p := newPipedClaude(t)
	filler := p.fill(t, 6000)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	model := "claude-" + strings.Repeat("m", 10000)
	result := awaitSet(t, startSetModel(ctx, &scriptedClaude{Controller: p.Controller}, model), 3*time.Second)
	native, ok := AsControllerError(result.err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("partial frame: %v", result.err)
	}
	if configuring, failed := p.state(); configuring || failed == nil {
		t.Fatalf("guard=%v stream failure=%v (the stream must be failed)", configuring, failed)
	}
	first := p.drain(t)
	time.Sleep(100 * time.Millisecond)
	written := append(first, p.drain(t)...)
	if len(written) <= filler || len(written) >= filler+len(model) {
		t.Fatalf("drained %d bytes after %d filler bytes; want a strict part of the frame", len(written), filler)
	}
}

// The get_settings readback is bounded the same way. A zero-byte readback
// failure after a written set_model leaves the switch unknown, never a
// definite failure.
func TestSetModelZeroByteReadbackLeavesTheSwitchUnknown(t *testing.T) {
	p := newPipedClaude(t)
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	done := startSetModel(ctx, &scriptedClaude{Controller: p.Controller}, "claude-sonnet-5-5")
	var frame map[string]any
	waitFor(t, func() bool {
		data := p.drain(t)
		return len(data) > 0 && json.Unmarshal(data, &frame) == nil
	})
	p.fill(t, 0)
	if _, err := p.answers.Write([]byte(emptySuccess(frame["request_id"].(string)) + "\n")); err != nil {
		t.Fatal(err)
	}
	result := awaitSet(t, done, 3*time.Second)
	native, ok := AsControllerError(result.err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("zero-byte readback after the switch: %v", result.err)
	}
	if configuring, failed := p.state(); configuring || failed != nil {
		t.Fatalf("guard=%v stream failure=%v (no byte of the readback was written)", configuring, failed)
	}
	if strings.Contains(string(p.drain(t)), "set_model") {
		t.Fatal("set_model was written again")
	}
}

// A step that ends while waiting for the answer to a completely written
// set_model is unknown, and leaves the session running: the guard is
// released, the stream is not failed, and no set_model byte follows.
func TestSetModelAnswerTimeoutAfterACompleteWriteKeepsTheSession(t *testing.T) {
	p := newPipedClaude(t)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	done := startSetModel(ctx, &scriptedClaude{Controller: p.Controller}, "claude-sonnet-5-5")
	var frame map[string]any
	waitFor(t, func() bool {
		data := p.drain(t)
		return len(data) > 0 && json.Unmarshal(data, &frame) == nil
	})
	if request, _ := frame["request"].(map[string]any); request["subtype"] != "set_model" {
		t.Fatalf("first frame=%v", frame)
	}
	result := awaitSet(t, done, 3*time.Second)
	native, ok := AsControllerError(result.err)
	if !ok || !native.OutcomeUnknown || native.DefiniteNoEffect {
		t.Fatalf("answer timeout after a complete write: %v", result.err)
	}
	if configuring, failed := p.state(); configuring || failed != nil {
		t.Fatalf("guard=%v stream failure=%v (the session must stay)", configuring, failed)
	}
	if after := p.drain(t); len(after) != 0 {
		t.Fatalf("bytes followed the timed-out switch: %q", after)
	}
	if p.Activity() != ActivityIdle {
		t.Fatalf("activity=%s", p.Activity())
	}
}

// A request whose context is already cancelled writes nothing even when
// the writer slot is free: the slot wait and ctx.Done are both ready, and
// select may pick either. The deadline is an hour away, so only the
// recheck after taking the slot can stop the write.
func TestControlWriteAfterCancellationWritesNothing(t *testing.T) {
	p := newPipedClaude(t)
	admitted := 0
	for attempt := 0; attempt < 200; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		cancel()
		err := p.writeControl(ctx, "set_model", map[string]any{"type": "control_request", "request_id": "x", "request": map[string]any{"subtype": "set_model", "model": "m"}})
		if native, ok := AsControllerError(err); !ok || !native.DefiniteNoEffect {
			admitted++
		}
	}
	written := p.drain(t)
	if len(written) != 0 || admitted != 0 {
		t.Fatalf("cancelled requests: %d of 200 were not refused, and %d bytes reached the pipe: %.200q", admitted, len(written), written)
	}
	if configuring, failed := p.state(); configuring || failed != nil || len(p.writerSlot()) != 0 || p.Activity() != ActivityIdle {
		t.Fatalf("guard=%v stream failure=%v slot held=%d activity=%s", configuring, failed, len(p.writerSlot()), p.Activity())
	}
}
