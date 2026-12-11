package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

const testCopilotSession = "db75235b-866a-4541-b93a-2858b8306a24"

// unattachedOwner is a bridge owner whose setup fails the test if reached.
func unattachedOwner(t *testing.T) *bridgeOwner {
	t.Helper()
	o := ownerFixture(t)
	o.factory = func(context.Context, context.Context) (*copilotRoom, error) {
		t.Error("request used a room")
		return nil, errors.New("unexpected setup")
	}
	return o
}

func TestRetiredReplyReturnsReinstallErrorWithoutRoomUse(t *testing.T) {
	o := unattachedOwner(t)
	response := encodeBridgeResult(Frame{Version: 2, Kind: "request", ID: "retired", Method: "chat.reply", Payload: json.RawMessage(`{}`)}, o.dispatch, context.Background())
	if response.Error == nil || response.Error.Code != "unsupported_method" || !strings.Contains(response.Error.Message, "reinstall") || response.ID != "retired" {
		t.Fatalf("retired method response = %+v", response)
	}
}

func TestBridgeFrameRoundTrip(t *testing.T) {
	hello, err := json.Marshal(Hello{ChildGeneration: 1,
		SessionID: testCopilotSession, ProjectRoot: filepath.Clean(connectortest.NativeFixturePath("/tmp/teamup-project")), ExtensionPID: 42,
		ExpectedRoomID: "prj_00000000000000000000000000",
	})
	if err != nil {
		t.Fatal(err)
	}
	frames := []Frame{
		{Version: 2, Kind: "hello", Payload: hello},
		{Version: 2, Kind: "request", ID: "req-1", Method: "chat.status", Payload: json.RawMessage(`{}`)},
		{Version: 2, Kind: "response", ID: "req-1", Payload: json.RawMessage(`{"connected":true}`)},
		{Version: 2, Kind: "response", ID: "req-2", Error: &FrameError{Code: "not_ready", Message: "not ready"}},
		{Version: 2, Kind: "event", Method: "session.idle", Payload: json.RawMessage(`{"aborted":false}`)},
		{Version: 2, Kind: "goodbye"},
	}
	var stream bytes.Buffer
	encoder := NewEncoder(&stream)
	for _, frame := range frames {
		if err := encoder.Encode(frame); err != nil {
			t.Fatalf("encode %+v: %v", frame, err)
		}
	}
	decoder := NewDecoder(&stream)
	for index, want := range frames {
		var got Frame
		if err := decoder.Decode(&got); err != nil {
			t.Fatalf("decode %d: %v", index, err)
		}
		if string(got.Payload) != string(want.Payload) || got.Version != want.Version || got.Kind != want.Kind ||
			got.ID != want.ID || got.Method != want.Method || !sameFrameError(got.Error, want.Error) {
			t.Fatalf("frame %d = %+v, want %+v", index, got, want)
		}
	}
	var extra Frame
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("final decode = %v, want EOF", err)
	}
}

func TestBridgeDecoderRejectsInvalidInput(t *testing.T) {
	hello := `{"version":2,"kind":"hello","payload":{"session_id":"` + testCopilotSession + `","project_root":"/tmp/project","extension_pid":1}}`
	tests := []struct {
		name  string
		input string
		want  error
	}{
		{name: "partial", input: hello, want: ErrTruncatedFrame},
		{name: "blank", input: "\n"},
		{name: "crlf", input: hello + "\r\n"},
		{name: "unknown field", input: strings.Replace(hello, `"kind":"hello"`, `"kind":"hello","extra":true`, 1) + "\n"},
		{name: "wrong version", input: strings.Replace(hello, `"version":2`, `"version":1`, 1) + "\n"},
		{name: "trailing json", input: hello + `{}` + "\n"},
		{name: "missing request id", input: `{"version":2,"kind":"request","method":"chat.status","payload":{}}` + "\n"},
		{name: "bad method", input: `{"version":2,"kind":"event","method":"Chat Status","payload":{}}` + "\n"},
		{name: "response both", input: `{"version":2,"kind":"response","id":"req-1","payload":{},"error":{"code":"bad","message":"bad"}}` + "\n"},
		{name: "noncanonical session", input: strings.Replace(hello, testCopilotSession, strings.ToUpper(testCopilotSession), 1) + "\n"},
		{name: "relative project", input: strings.Replace(hello, "/tmp/project", "relative", 1) + "\n"},
		{name: "zero pid", input: strings.Replace(hello, `"extension_pid":1`, `"extension_pid":0`, 1) + "\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var frame Frame
			err := NewDecoder(strings.NewReader(test.input)).Decode(&frame)
			if err == nil {
				t.Fatal("invalid input was accepted")
			}
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestBridgeFrameSizeLimits(t *testing.T) {
	largeValidPayload := json.RawMessage(`{"text":"` + strings.Repeat("x", 64<<10) + `"}`)
	var stream bytes.Buffer
	if err := NewEncoder(&stream).Encode(Frame{
		Version: 2, Kind: "event", Method: "test.event", Payload: largeValidPayload,
	}); err != nil {
		t.Fatalf("large valid encode = %v", err)
	}
	var large Frame
	if err := NewDecoder(&stream).Decode(&large); err != nil || !bytes.Equal(large.Payload, largeValidPayload) {
		t.Fatalf("large valid decode bytes=%d err=%v", len(large.Payload), err)
	}

	oversizedLine := strings.Repeat("x", MaxBridgeFrameBytes) + "\n"
	var frame Frame
	if err := NewDecoder(strings.NewReader(oversizedLine)).Decode(&frame); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized decode = %v", err)
	}

	oversizedPayload := json.RawMessage(`"` + strings.Repeat("x", MaxBridgePayloadBytes) + `"`)
	err := NewEncoder(io.Discard).Encode(Frame{
		Version: 2, Kind: "event", Method: "test.event", Payload: oversizedPayload,
	})
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized encode = %v", err)
	}
}

func TestBridgeEncoderCompletesPartialWrites(t *testing.T) {
	writer := &shortWriter{maximum: 7}
	frame := Frame{Version: 2, Kind: "event", Method: "test.event", Payload: json.RawMessage(`{"ok":true}`)}
	if err := NewEncoder(writer).Encode(frame); err != nil {
		t.Fatal(err)
	}
	var decoded Frame
	if err := NewDecoder(bytes.NewReader(writer.buffer.Bytes())).Decode(&decoded); err != nil {
		t.Fatal(err)
	}
}

func TestBridgeEncoderKeepsConcurrentFramesWhole(t *testing.T) {
	var stream lockedBuffer
	encoder := NewEncoder(&stream)
	const writers = 32
	var group sync.WaitGroup
	for index := range writers {
		group.Add(1)
		go func() {
			defer group.Done()
			frame := Frame{
				Version: 2, Kind: "event", Method: "test.concurrent",
				Payload: json.RawMessage(`{"index":` + json.Number(string(rune('0'+index%10))).String() + `}`),
			}
			if err := encoder.Encode(frame); err != nil {
				t.Errorf("encode: %v", err)
			}
		}()
	}
	group.Wait()
	decoder := NewDecoder(bytes.NewReader(stream.Bytes()))
	for range writers {
		var frame Frame
		if err := decoder.Decode(&frame); err != nil {
			t.Fatalf("decode concurrent frame: %v", err)
		}
	}
}

func TestDecodePayloadIsStrict(t *testing.T) {
	type payload struct {
		Value string `json:"value"`
	}
	var target payload
	if err := DecodePayload(json.RawMessage(`{"value":"ok"}`), &target); err != nil || target.Value != "ok" {
		t.Fatalf("decode = %+v, %v", target, err)
	}
	if err := DecodePayload(json.RawMessage(`{"value":"ok","extra":true}`), &target); err == nil {
		t.Fatal("unknown field accepted")
	}
	if err := DecodePayload(json.RawMessage(`{"value":"ok"} {}`), &target); err == nil {
		t.Fatal("trailing payload accepted")
	}
}

func TestRunBridgeIgnoresReportedProjectRoot(t *testing.T) {
	var input bytes.Buffer
	inputEncoder := NewEncoder(&input)
	helloPayload, _ := json.Marshal(Hello{ChildGeneration: 1,
		SessionID: testCopilotSession, ProjectRoot: filepath.Clean(connectortest.NativeFixturePath("/tmp/teamup-project")), ExtensionPID: 42,
		ExpectedRoomID: "prj_00000000000000000000000000",
	})
	if err := inputEncoder.Encode(Frame{Version: 2, Kind: "hello", Payload: helloPayload}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := RunBridge(context.Background(), &input, &output); err == nil || !strings.Contains(err.Error(), "discover Copilot Teamup room") {
		t.Fatalf("reported root should not be compared; error = %v", err)
	}
	if output.Len() != 0 {
		t.Fatalf("mismatched project emitted a ready frame: %q", output.Bytes())
	}
}

func TestRunBridgeIgnoresReportedLauncherPID(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	var input bytes.Buffer
	payload, _ := json.Marshal(Hello{ChildGeneration: 1,
		SessionID: testCopilotSession, ProjectRoot: root, ExtensionPID: os.Getppid() + 1,
		ExpectedRoomID: "prj_00000000000000000000000000",
	})
	if err := NewEncoder(&input).Encode(Frame{Version: 2, Kind: "hello", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if err := RunBridge(context.Background(), &input, io.Discard); err == nil || !strings.Contains(err.Error(), "discover Copilot Teamup room") {
		t.Fatalf("reported launcher pid should not be compared; error = %v", err)
	}
}

func TestBridgePingRequiresEmptyPayload(t *testing.T) {
	o := unattachedOwner(t)
	if _, err := o.dispatch(context.Background(), "bridge.ping", json.RawMessage(`{"unexpected":true}`)); err == nil {
		t.Fatal("bridge ping accepted an unexpected payload field")
	}
	result, err := o.dispatch(context.Background(), "bridge.ping", json.RawMessage(`{}`))
	if err != nil || result == nil {
		t.Fatalf("empty bridge ping = %#v, %v", result, err)
	}
}

func TestRunBridgeRejectsIdentityConflictAndUnexpectedFrames(t *testing.T) {
	conflict := json.RawMessage(`{"session_id":"` + testCopilotSession + `","invocation_session_id":"c1111111-1111-4111-8111-111111111111","project_root":"/tmp/teamup-project","extension_pid":42}`)
	var input bytes.Buffer
	if err := NewEncoder(&input).Encode(Frame{Version: 2, Kind: "hello", Payload: conflict}); err == nil {
		t.Fatal("conflicting invocation identity was encoded")
	}

	request := `{"version":2,"kind":"request","id":"req-1","method":"bridge.ping","payload":{}}` + "\n"
	if err := RunBridge(context.Background(), strings.NewReader(request), io.Discard); err == nil ||
		!strings.Contains(err.Error(), "first frame must be hello") {
		t.Fatalf("first request error = %v", err)
	}
}

func TestRunBridgeEOFAndCancellation(t *testing.T) {
	helloPayload, _ := json.Marshal(Hello{ChildGeneration: 1,
		SessionID: testCopilotSession, ProjectRoot: filepath.Clean(connectortest.NativeFixturePath("/tmp/teamup-project")), ExtensionPID: 42,
		ExpectedRoomID: "prj_00000000000000000000000000",
	})
	var input bytes.Buffer
	if err := NewEncoder(&input).Encode(Frame{Version: 2, Kind: "hello", Payload: helloPayload}); err != nil {
		t.Fatal(err)
	}
	if err := RunBridge(context.Background(), &input, io.Discard); err == nil || !strings.Contains(err.Error(), "discover Copilot Teamup room") {
		t.Fatalf("hello for another root = %v", err)
	}

	input.Reset()
	if err := NewEncoder(&input).Encode(Frame{Version: 2, Kind: "hello", Payload: helloPayload}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := RunBridge(ctx, &input, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled bridge = %v", err)
	}

	if err := RunBridge(context.Background(), strings.NewReader(""), io.Discard); err == nil ||
		!strings.Contains(err.Error(), "closed before hello") {
		t.Fatalf("empty bridge = %v", err)
	}
}

func TestRunBridgeCancellationClosesOwnedInput(t *testing.T) {
	reader, writer := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- RunBridge(ctx, reader, io.Discard)
	}()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled bridge = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled bridge did not close its input")
	}
	_ = writer.Close()
}

func sameFrameError(left, right *FrameError) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

type shortWriter struct {
	maximum int
	buffer  bytes.Buffer
}

func (writer *shortWriter) Write(data []byte) (int, error) {
	if len(data) > writer.maximum {
		data = data[:writer.maximum]
	}
	return writer.buffer.Write(data)
}

func (buffer *lockedBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.b.Write(data)
}

func (buffer *lockedBuffer) Bytes() []byte {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return append([]byte(nil), buffer.b.Bytes()...)
}

func TestCopilotOwnDeliveryBridgeVersion(t *testing.T) {
	if BridgeProtocolVersion != 2 {
		t.Fatalf("bridge version = %d; want 2", BridgeProtocolVersion)
	}
	const diagnostic = "The Teamup extension for Copilot is out of date. Run `teamup-core connector copilot install` in this project again."
	for _, version := range []int{0, 1, 3} {
		if err := (Frame{Version: version, Kind: "hello"}).Validate(); err == nil || err.Error() != diagnostic {
			t.Fatalf("version %d refusal = %v", version, err)
		}
	}
}
