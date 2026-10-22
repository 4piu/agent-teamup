package codexproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
)

const (
	testBindingID = "bnd_000102030405060708090a0b0c0d0e0f"
	testThreadID  = "123e4567-e89b-12d3-a456-426614174000"
	testMemberID  = "mem_00000000000000000000000000"
)

var fixtureBuild struct {
	sync.Once
	path string
	err  error
	dir  string
}

func TestProxyEmitsOnlyProvenAttachEvidence(t *testing.T) {
	result := runFixture(t, "success", 0)
	if result.runErr != nil {
		t.Fatal(result.runErr)
	}
	if result.evidence.MemberID != testMemberID || result.evidence.NativeSubject != testThreadID || result.evidence.BindingID != testBindingID {
		t.Fatalf("evidence=%+v", result.evidence)
	}
	if !strings.Contains(result.output, `"structuredContent"`) || !strings.Contains(result.output, testMemberID) {
		t.Fatalf("connector response was not forwarded: %s", result.output)
	}
}

func TestProxyCanLaunchBeforeNativeIdentityIsArmed(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenEvidence(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	reader, writer := io.Pipe()
	var output bytes.Buffer
	runResult := make(chan error, 1)
	go func() {
		runResult <- Run(testContext(t), reader, &output, fixtureOptions(t, listener.Path(), "success", 0))
	}()
	if err := listener.WaitConnected(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatalf("same identity was not idempotent: %v", err)
	}
	if err := listener.Arm("223e4567-e89b-12d3-a456-426614174000"); err == nil {
		t.Fatal("listener identity was replaced")
	}
	type accepted struct {
		evidence AttachEvidence
		err      error
	}
	acceptResult := make(chan accepted, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	go func() {
		evidence, err := listener.Accept(ctx)
		acceptResult <- accepted{evidence: evidence, err: err}
	}()
	request := `{"jsonrpc":"2.0","id":"attach-1","method":"tools/call","params":{"name":"attach","arguments":{"native_subject":"` + testThreadID + `"}}}` + "\n"
	if _, err := io.WriteString(writer, request); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-runResult; err != nil {
		t.Fatal(err)
	}
	acceptedEvidence := <-acceptResult
	if acceptedEvidence.err != nil || acceptedEvidence.evidence.NativeSubject != testThreadID {
		t.Fatalf("evidence=%+v err=%v", acceptedEvidence.evidence, acceptedEvidence.err)
	}
}

func TestProxyRejectsAttachBeforeNativeIdentityIsArmed(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenLifecycle(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	reader, writer := io.Pipe()
	runResult := make(chan error, 1)
	go func() {
		runResult <- Run(testContext(t), reader, io.Discard, fixtureOptions(t, listener.Path(), "success", 0))
	}()
	if err := listener.WaitConnected(testContext(t)); err != nil {
		t.Fatal(err)
	}
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"attach"}}` + "\n"
	if _, err := io.WriteString(writer, request); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	if err := <-runResult; err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if evidence, err := listener.AwaitAttach(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unarmed attach produced evidence=%+v err=%v", evidence, err)
	}
}

func TestProxyRejectsUnprovenAttachEvidence(t *testing.T) {
	for _, mode := range []string{"subject-mismatch", "member-malformed", "error", "malformed-result", "malformed-json", "id-mismatch", "eof"} {
		t.Run(mode, func(t *testing.T) {
			result := runFixture(t, mode, 0)
			if result.runErr != nil {
				t.Fatalf("transparent proxy returned connector-content error: %v", result.runErr)
			}
			if result.evidenceErr == nil {
				t.Fatalf("mode %s emitted evidence or unexpected error: evidence=%+v err=%v", mode, result.evidence, result.evidenceErr)
			}
		})
	}
}

func TestObserverPendingRequestsAreBounded(t *testing.T) {
	observer := newObserver(testBindingID)
	for index := 0; index < maximumPendingRPC+100; index++ {
		observer.request([]byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/list","params":{}}`, index+1)))
	}
	if len(observer.pending) != maximumPendingRPC {
		t.Fatalf("pending requests=%d", len(observer.pending))
	}
}

func TestObserverEvidenceIsOneShotAfterProof(t *testing.T) {
	observer := newObserver(testBindingID)
	request := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"attach"}}`)
	response := []byte(`{"jsonrpc":"2.0","id":1,"result":{"isError":false,"structuredContent":{"attached":true,"member_id":"` + testMemberID + `","native_subject":"` + testThreadID + `"}}}`)
	observer.request(request)
	if _, emit := observer.response(response); !emit {
		t.Fatal("first proven response was not observed")
	}
	observer.completeEvidence()
	observer.request(request)
	if _, emit := observer.response(response); emit {
		t.Fatal("evidence was emitted twice")
	}
}

func TestProxyDrainsDelayedResponseAfterClientEOF(t *testing.T) {
	result := runFixture(t, "delayed-success", 125*time.Millisecond)
	if result.runErr != nil || result.evidenceErr != nil || !strings.Contains(result.output, `"attached":true`) {
		t.Fatalf("drain result: run=%v evidence=%+v evidenceErr=%v output=%s", result.runErr, result.evidence, result.evidenceErr, result.output)
	}
}

func TestLifecycleDrainWaitsForConnectorAndFencesReconnect(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenEvidence(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	reader, writer := io.Pipe()
	runResult := make(chan error, 1)
	go func() {
		runResult <- Run(testContext(t), reader, io.Discard, fixtureOptions(t, listener.Path(), "success", 0))
	}()
	if err := listener.WaitConnected(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
	drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	drained, err := listener.Drain(drainCtx)
	if err != nil || !drained.Graceful {
		t.Fatalf("drain=%+v err=%v", drained, err)
	}
	if err := <-runResult; err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()

	options := fixtureOptions(t, listener.Path(), "success", 0)
	options.ConnectorExecutable = "/nonexistent/connector-must-not-launch"
	if err := Run(testContext(t), strings.NewReader(""), io.Discard, options); err != nil {
		t.Fatalf("drain-fenced reconnect launched connector: %v", err)
	}
}

func TestLifecycleDrainWithoutPeerInstallsFenceAndFencesReconnect(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenLifecycle(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	drained, err := listener.Drain(testContext(t))
	if err != nil || drained.Graceful || drained.Outcome != DrainOutcomeNoPeer {
		t.Fatalf("no-peer drain=%+v err=%v", drained, err)
	}
	client, alreadyDraining, err := connectLifecycle(testContext(t), listener.Path(), testBindingID)
	if err != nil || !alreadyDraining || client != nil {
		t.Fatalf("reconnect client=%v draining=%t err=%v", client, alreadyDraining, err)
	}
}

func TestLifecycleDrainLinearizesHandshakingPeerWithFence(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenLifecycle(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	registrationEntered := make(chan struct{})
	releaseRegistration := make(chan struct{})
	listener.beforeReady = func() {
		close(registrationEntered)
		<-releaseRegistration
	}
	type handshakeResult struct {
		ready lifecycleMessage
		err   error
	}
	handshake := make(chan handshakeResult, 1)
	go func() {
		connection, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: listener.Path(), Net: "unix"})
		if err != nil {
			handshake <- handshakeResult{err: err}
			return
		}
		defer connection.Close()
		reader := bufio.NewReader(connection)
		if err = writeEvidenceLine(connection, lifecycleMessage{Type: "hello", Version: lifecycleVersion, BindingID: testBindingID}); err != nil {
			handshake <- handshakeResult{err: err}
			return
		}
		var ready lifecycleMessage
		err = readEvidenceLine(reader, &ready)
		handshake <- handshakeResult{ready: ready, err: err}
	}()
	<-registrationEntered

	drainResult := make(chan struct {
		result DrainResult
		err    error
	}, 1)
	go func() {
		result, err := listener.Drain(testContext(t))
		drainResult <- struct {
			result DrainResult
			err    error
		}{result, err}
	}()
	deadline := time.Now().Add(time.Second)
	for {
		listener.mu.Lock()
		draining := listener.draining
		listener.mu.Unlock()
		if draining {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("drain fence was not installed")
		}
		time.Sleep(time.Millisecond)
	}
	close(releaseRegistration)
	registered := <-handshake
	if registered.err != nil || registered.ready.Drain == nil || !*registered.ready.Drain {
		t.Fatalf("stale readiness escaped fence: ready=%+v err=%v", registered.ready, registered.err)
	}
	drained := <-drainResult
	if drained.err != nil || drained.result.Graceful || drained.result.Outcome != DrainOutcomeNoPeer {
		t.Fatalf("handshake drain=%+v err=%v", drained.result, drained.err)
	}
	listener.mu.Lock()
	active := listener.active
	listener.mu.Unlock()
	if active != nil {
		t.Fatal("draining handshake became active")
	}
}

func TestLifecycleDrainReportsActivePeerLostBeforeAcknowledgement(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenLifecycle(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connection, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: listener.Path(), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(connection)
	if err = writeEvidenceLine(connection, lifecycleMessage{Type: "hello", Version: lifecycleVersion, BindingID: testBindingID}); err != nil {
		t.Fatal(err)
	}
	var ready lifecycleMessage
	if err = readEvidenceLine(reader, &ready); err != nil || ready.Drain == nil || *ready.Drain {
		t.Fatalf("ready=%+v err=%v", ready, err)
	}
	if err = listener.WaitConnected(testContext(t)); err != nil {
		t.Fatal(err)
	}
	drainResult := make(chan error, 1)
	go func() {
		_, err := listener.Drain(testContext(t))
		drainResult <- err
	}()
	var drain lifecycleMessage
	if err = readEvidenceLine(reader, &drain); err != nil || drain.Type != "drain" {
		t.Fatalf("drain=%+v err=%v", drain, err)
	}
	_ = connection.Close()
	if err = <-drainResult; err == nil {
		t.Fatal("lost active-peer acknowledgement was treated as drained")
	}
}

func TestLifecycleDrainReportsForcedConnectorStop(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenLifecycle(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	reader, writer := io.Pipe()
	options := fixtureOptions(t, listener.Path(), "hang", 0)
	options.DrainTimeout = 50 * time.Millisecond
	var output lockedBuffer
	runResult := make(chan error, 1)
	go func() { runResult <- Run(testContext(t), reader, &output, options) }()
	if err := listener.WaitConnected(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"attach"}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for !strings.Contains(output.String(), "fixture/hanging") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !strings.Contains(output.String(), "fixture/hanging") {
		t.Fatal("fixture did not enter its non-graceful state")
	}
	drainCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	drained, err := listener.Drain(drainCtx)
	if err != nil || drained.Graceful {
		t.Fatalf("forced drain=%+v err=%v", drained, err)
	}
	if err := <-runResult; err == nil {
		t.Fatal("forced connector stop was reported as graceful proxy exit")
	}
	_ = writer.Close()
}

func TestProxyForwardsNonAttachWithoutEvidence(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenEvidence(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var output bytes.Buffer
	reader, writer := io.Pipe()
	runResult := make(chan error, 1)
	go func() {
		runResult <- Run(testContext(t), reader, &output, fixtureOptions(t, listener.Path(), "success", 0))
	}()
	if err := listener.WaitConnected(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	if err := <-runResult; err != nil || !strings.Contains(output.String(), `"name":"attach"`) {
		t.Fatalf("non-attach forwarding: %v %s", err, output.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()
	if evidence, err := listener.Accept(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("non-attach emitted evidence=%+v err=%v", evidence, err)
	}
}

// The connector's diagnostics reach the proxy's stderr instead of vanishing;
// a failed wake-up is reported there.
func TestProxyForwardsConnectorDiagnostics(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenEvidence(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	options := fixtureOptions(t, listener.Path(), "success", 0)
	options.ConnectorArgs = append([]string{"-c", `echo "teamup: connector diagnostic" >&2; exec "$0" "$@"`, options.ConnectorExecutable}, options.ConnectorArgs...)
	options.ConnectorExecutable = "/bin/sh"
	var diagnostics lockedBuffer
	options.Diagnostics = &diagnostics
	var output bytes.Buffer
	reader, writer := io.Pipe()
	runResult := make(chan error, 1)
	go func() { runResult <- Run(testContext(t), reader, &output, options) }()
	if err := listener.WaitConnected(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	if err := <-runResult; err != nil {
		t.Fatal(err)
	}
	if got := diagnostics.String(); got != "teamup: connector diagnostic\n" {
		t.Fatalf("connector diagnostics = %q", got)
	}
}

func TestProxyCancellationStopsOwnedConnector(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenEvidence(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	reader, writer := io.Pipe()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()
	options := fixtureOptions(t, listener.Path(), "hang", 0)
	options.DrainTimeout = 75 * time.Millisecond
	result := make(chan error, 1)
	go func() { result <- Run(ctx, reader, io.Discard, options) }()
	if err := listener.WaitConnected(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"attach"}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cancelled proxy error=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled proxy did not stop its connector")
	}
}

func TestEvidenceListenerRequiresPrivateOwnedDirectory(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenEvidence(directory, testBindingID); err == nil {
		t.Fatal("world-accessible evidence directory accepted")
	}
	if _, err := ListenEvidence(privateDirectory(t), "binding-label"); err == nil {
		t.Fatal("noncanonical binding correlation accepted")
	}
	listener, err := ListenEvidence(privateDirectory(t), testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.Arm("not-a-thread"); err == nil {
		t.Fatal("noncanonical native identity accepted")
	}
}

type fixtureResult struct {
	output      string
	runErr      error
	evidence    AttachEvidence
	evidenceErr error
}

func runFixture(t *testing.T, mode string, delay time.Duration) fixtureResult {
	t.Helper()
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenEvidence(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	request := `{"jsonrpc":"2.0","id":"attach-1","method":"tools/call","params":{"name":"attach","arguments":{"native_subject":"` + testThreadID + `"}}}` + "\n"
	var output bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	if mode == "success" || mode == "delayed-success" {
		cancel()
		ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	}
	defer cancel()
	type accepted struct {
		evidence AttachEvidence
		err      error
	}
	acceptResult := make(chan accepted, 1)
	go func() {
		evidence, err := listener.Accept(ctx)
		acceptResult <- accepted{evidence: evidence, err: err}
	}()
	reader, writer := io.Pipe()
	runResult := make(chan error, 1)
	go func() {
		runResult <- Run(testContext(t), reader, &output, fixtureOptions(t, listener.Path(), mode, delay))
	}()
	if err := listener.WaitConnected(testContext(t)); err != nil {
		t.Fatal(err)
	}
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, request); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	runErr := <-runResult
	acceptedEvidence := <-acceptResult
	evidence, evidenceErr := acceptedEvidence.evidence, acceptedEvidence.err
	return fixtureResult{output: output.String(), runErr: runErr, evidence: evidence, evidenceErr: evidenceErr}
}

func fixtureOptions(t *testing.T, evidencePath, mode string, delay time.Duration) Options {
	t.Helper()
	directory := privateDirectory(t)
	return Options{
		ConnectorExecutable: fixtureBinary(t),
		ConnectorArgs: []string{
			"--mode", mode, "--member-id", testMemberID, "--native-subject", testThreadID, "--delay", delay.String(),
		},
		Directory: directory, BindingID: testBindingID,
		EvidenceSocket: evidencePath, DrainTimeout: time.Second,
	}
}

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	code := m.Run()
	if fixtureBuild.dir != "" {
		_ = os.RemoveAll(fixtureBuild.dir)
	}
	os.Exit(code)
}

func fixtureBinary(t *testing.T) string {
	t.Helper()
	fixtureBuild.Do(func() {
		fixtureBuild.dir, fixtureBuild.err = os.MkdirTemp("", "teamup-fake-codex-mcp.")
		if fixtureBuild.err != nil {
			return
		}
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			fixtureBuild.err = errors.New("locate fake connector source")
			return
		}
		source := filepath.Clean(filepath.Join(filepath.Dir(file), "../../../../conformance/fixture-codex-mcp"))
		fixtureBuild.path = filepath.Join(fixtureBuild.dir, "fixture-codex-mcp")
		command := exec.Command("go", "build", "-o", fixtureBuild.path, ".")
		command.Dir = source
		command.Env = append(os.Environ(), "GOWORK=off")
		if output, err := command.CombinedOutput(); err != nil {
			fixtureBuild.err = errors.New(err.Error() + ": " + string(output))
		}
	})
	if fixtureBuild.err != nil {
		t.Fatal(fixtureBuild.err)
	}
	return fixtureBuild.path
}

func privateDirectory(t *testing.T) string {
	t.Helper()
	directory, err := os.MkdirTemp("", "tu.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (buffer *lockedBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.b.Write(value)
}

func (buffer *lockedBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.b.String()
}

// Claude's attach result is bounded text: the receipt is the leading JSON
// value of the first text block, and instruction updates may follow it.
func TestObserverAcceptsTextAttachReceipt(t *testing.T) {
	receipt := `{"attached":true,"member_id":"` + testMemberID + `","authority_epoch":1,"native_subject":"` + testThreadID + `"}`
	for name, text := range map[string]string{
		"plain":     receipt,
		"decorated": receipt + "\n\n# Channel instruction updates\n[{\"channel_id\":\"chn_x\",\"state\":\"current\"}]",
	} {
		t.Run(name, func(t *testing.T) {
			observer := newObserver(testBindingID)
			observer.request([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"attach"}}`))
			encoded, _ := json.Marshal(text)
			evidence, emit := observer.response([]byte(`{"jsonrpc":"2.0","id":7,"result":{"content":[{"type":"text","text":` + string(encoded) + `}]}}`))
			if !emit || evidence.MemberID != testMemberID || evidence.NativeSubject != testThreadID || evidence.BindingID != testBindingID {
				t.Fatalf("text receipt evidence=%+v emit=%t", evidence, emit)
			}
		})
	}
}

func TestObserverRejectsUnprovenTextAttachReceipt(t *testing.T) {
	for name, result := range map[string]string{
		"error":        `{"isError":true,"content":[{"type":"text","text":"{\"attached\":true,\"member_id\":\"` + testMemberID + `\",\"native_subject\":\"` + testThreadID + `\"}"}]}`,
		"not-attached": `{"content":[{"type":"text","text":"{\"attached\":false,\"member_id\":\"` + testMemberID + `\",\"native_subject\":\"` + testThreadID + `\"}"}]}`,
		"prose":        `{"content":[{"type":"text","text":"attached as ` + testMemberID + `"}]}`,
		"oversized":    `{"content":[{"type":"text","text":"[oversized result: exceeds max_tool_result_bytes; returned whole]\n{\"attached\":true,\"member_id\":\"` + testMemberID + `\",\"native_subject\":\"` + testThreadID + `\"}"}]}`,
		"bad-subject":  `{"content":[{"type":"text","text":"{\"attached\":true,\"member_id\":\"` + testMemberID + `\",\"native_subject\":\"other\"}"}]}`,
		"not-text":     `{"content":[{"type":"image","text":"{\"attached\":true,\"member_id\":\"` + testMemberID + `\",\"native_subject\":\"` + testThreadID + `\"}"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			observer := newObserver(testBindingID)
			observer.request([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"attach"}}`))
			if evidence, emit := observer.response([]byte(`{"jsonrpc":"2.0","id":7,"result":` + result + `}`)); emit {
				t.Fatalf("unproven text receipt emitted evidence %+v", evidence)
			}
		})
	}
}
