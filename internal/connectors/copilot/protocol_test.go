package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

const testCopilotSession = "db75235b-866a-4541-b93a-2858b8306a24"

func TestBridgeFrameRoundTrip(t *testing.T) {
	hello, err := json.Marshal(Hello{
		SessionID: testCopilotSession, ProjectRoot: "/tmp/teamup-project", ExtensionPID: 42,
	})
	if err != nil {
		t.Fatal(err)
	}
	frames := []Frame{
		{Version: 1, Kind: "hello", Payload: hello},
		{Version: 1, Kind: "request", ID: "req-1", Method: "chat.status", Payload: json.RawMessage(`{}`)},
		{Version: 1, Kind: "response", ID: "req-1", Payload: json.RawMessage(`{"connected":true}`)},
		{Version: 1, Kind: "response", ID: "req-2", Error: &FrameError{Code: "not_ready", Message: "not ready"}},
		{Version: 1, Kind: "event", Method: "session.idle", Payload: json.RawMessage(`{"aborted":false}`)},
		{Version: 1, Kind: "goodbye"},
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
	hello := `{"version":1,"kind":"hello","payload":{"session_id":"` + testCopilotSession + `","project_root":"/tmp/project","extension_pid":1}}`
	tests := []struct {
		name  string
		input string
		want  error
	}{
		{name: "partial", input: hello, want: ErrTruncatedFrame},
		{name: "blank", input: "\n"},
		{name: "crlf", input: hello + "\r\n"},
		{name: "unknown field", input: strings.Replace(hello, `"kind":"hello"`, `"kind":"hello","extra":true`, 1) + "\n"},
		{name: "wrong version", input: strings.Replace(hello, `"version":1`, `"version":2`, 1) + "\n"},
		{name: "trailing json", input: hello + `{}` + "\n"},
		{name: "missing request id", input: `{"version":1,"kind":"request","method":"chat.status","payload":{}}` + "\n"},
		{name: "bad method", input: `{"version":1,"kind":"event","method":"Chat Status","payload":{}}` + "\n"},
		{name: "response both", input: `{"version":1,"kind":"response","id":"req-1","payload":{},"error":{"code":"bad","message":"bad"}}` + "\n"},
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
		Version: 1, Kind: "event", Method: "test.event", Payload: largeValidPayload,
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
		Version: 1, Kind: "event", Method: "test.event", Payload: oversizedPayload,
	})
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("oversized encode = %v", err)
	}
}

func TestBridgeEncoderCompletesPartialWrites(t *testing.T) {
	writer := &shortWriter{maximum: 7}
	frame := Frame{Version: 1, Kind: "event", Method: "test.event", Payload: json.RawMessage(`{"ok":true}`)}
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
				Version: 1, Kind: "event", Method: "test.concurrent",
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

func TestRunBridgeC1Lifecycle(t *testing.T) {
	var input bytes.Buffer
	inputEncoder := NewEncoder(&input)
	helloPayload, _ := json.Marshal(Hello{
		SessionID: testCopilotSession, InvocationSessionID: testCopilotSession,
		ProjectRoot: "/tmp/teamup-project", ExtensionPID: 42,
	})
	for _, frame := range []Frame{
		{Version: 1, Kind: "hello", Payload: helloPayload},
		{Version: 1, Kind: "request", ID: "ping-1", Method: "bridge.ping", Payload: json.RawMessage(`{}`)},
		{Version: 1, Kind: "request", ID: "chat-1", Method: "chat.send", Payload: json.RawMessage(`{}`)},
		{Version: 1, Kind: "goodbye"},
	} {
		if err := inputEncoder.Encode(frame); err != nil {
			t.Fatal(err)
		}
	}

	var output bytes.Buffer
	if err := RunBridge(context.Background(), &input, &output); err != nil {
		t.Fatal(err)
	}
	decoder := NewDecoder(&output)
	var ready Frame
	if err := decoder.Decode(&ready); err != nil || ready.Kind != "event" || ready.Method != "bridge.ready" {
		t.Fatalf("ready = %+v, %v", ready, err)
	}
	var readyPayload struct {
		AdapterID      string `json:"adapter_id"`
		AdapterVersion string `json:"adapter_version"`
		NativeSubject  string `json:"native_subject"`
		ChatEnabled    bool   `json:"chat_enabled"`
	}
	if err := DecodePayload(ready.Payload, &readyPayload); err != nil ||
		readyPayload.NativeSubject != testCopilotSession || readyPayload.ChatEnabled {
		t.Fatalf("ready payload = %+v, %v", readyPayload, err)
	}
	var ping Frame
	if err := decoder.Decode(&ping); err != nil || ping.ID != "ping-1" || ping.Error != nil {
		t.Fatalf("ping = %+v, %v", ping, err)
	}
	var disabled Frame
	if err := decoder.Decode(&disabled); err != nil || disabled.ID != "chat-1" ||
		disabled.Error == nil || disabled.Error.Code != "not_ready" {
		t.Fatalf("disabled = %+v, %v", disabled, err)
	}
	var end Frame
	if err := decoder.Decode(&end); !errors.Is(err, io.EOF) {
		t.Fatalf("end = %v", err)
	}
}

func TestRunBridgeRejectsIdentityConflictAndUnexpectedFrames(t *testing.T) {
	otherSession := "c1111111-1111-4111-8111-111111111111"
	conflict, _ := json.Marshal(Hello{
		SessionID: testCopilotSession, InvocationSessionID: otherSession,
		ProjectRoot: "/tmp/teamup-project", ExtensionPID: 42,
	})
	var input bytes.Buffer
	if err := NewEncoder(&input).Encode(Frame{Version: 1, Kind: "hello", Payload: conflict}); err == nil {
		t.Fatal("conflicting invocation identity was encoded")
	}

	request := `{"version":1,"kind":"request","id":"req-1","method":"bridge.ping","payload":{}}` + "\n"
	if err := RunBridge(context.Background(), strings.NewReader(request), io.Discard); err == nil ||
		!strings.Contains(err.Error(), "first frame must be hello") {
		t.Fatalf("first request error = %v", err)
	}
}

func TestRunBridgeEOFAndCancellation(t *testing.T) {
	helloPayload, _ := json.Marshal(Hello{
		SessionID: testCopilotSession, ProjectRoot: "/tmp/teamup-project", ExtensionPID: 42,
	})
	var input bytes.Buffer
	if err := NewEncoder(&input).Encode(Frame{Version: 1, Kind: "hello", Payload: helloPayload}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := RunBridge(context.Background(), &input, &output); err != nil {
		t.Fatalf("clean EOF = %v", err)
	}

	input.Reset()
	if err := NewEncoder(&input).Encode(Frame{Version: 1, Kind: "hello", Payload: helloPayload}); err != nil {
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

func TestRunBridgeExitsWhenExtensionClosesOutputSide(t *testing.T) {
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	result := make(chan error, 1)
	go func() {
		result <- RunBridge(context.Background(), inputReader, outputWriter)
	}()

	helloPayload, err := json.Marshal(Hello{
		SessionID: testCopilotSession, ProjectRoot: "/tmp/project", ExtensionPID: 42,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := NewEncoder(inputWriter).Encode(Frame{
		Version: BridgeProtocolVersion, Kind: "hello", Payload: helloPayload,
	}); err != nil {
		t.Fatal(err)
	}
	var ready Frame
	if err := NewDecoder(outputReader).Decode(&ready); err != nil {
		t.Fatal(err)
	}
	if ready.Kind != "event" || ready.Method != "bridge.ready" {
		t.Fatalf("ready frame = %+v", ready)
	}
	if err := outputReader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := NewEncoder(inputWriter).Encode(Frame{
		Version: BridgeProtocolVersion, Kind: "request", ID: "ping-1", Method: "bridge.ping",
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-result:
		if err == nil {
			t.Fatal("bridge treated closed output side as a clean shutdown")
		}
	case <-time.After(time.Second):
		t.Fatal("bridge remained alive after the heartbeat exposed a closed output side")
	}
	_ = inputWriter.Close()
	_ = outputWriter.Close()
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
