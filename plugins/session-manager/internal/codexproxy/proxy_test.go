package codexproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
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

	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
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

func TestProxyForwardsNonAttachWithoutEvidence(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenEvidence(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	err = Run(testContext(t), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`+"\n"), &output,
		fixtureOptions(t, listener.Path(), "success", 0))
	if err != nil || !strings.Contains(output.String(), `"result":{}`) {
		t.Fatalf("non-attach forwarding: %v %s", err, output.String())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()
	if evidence, err := listener.Accept(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("non-attach emitted evidence=%+v err=%v", evidence, err)
	}
}

func TestProxyCancellationStopsOwnedConnector(t *testing.T) {
	runtimeDirectory := privateDirectory(t)
	listener, err := ListenEvidence(runtimeDirectory, testBindingID)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Millisecond)
	defer cancel()
	options := fixtureOptions(t, listener.Path(), "hang", 0)
	options.DrainTimeout = 75 * time.Millisecond
	result := make(chan error, 1)
	go func() { result <- Run(ctx, reader, io.Discard, options) }()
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
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatalf("same identity was not idempotent: %v", err)
	}
	if err := listener.Arm("223e4567-e89b-12d3-a456-426614174000"); err == nil {
		t.Fatal("listener identity was replaced")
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
	if err := listener.Arm(testThreadID); err != nil {
		t.Fatal(err)
	}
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
	runErr := Run(testContext(t), strings.NewReader(request), &output, fixtureOptions(t, listener.Path(), mode, delay))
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
