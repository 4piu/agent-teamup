// Package codexproxy transparently wraps the public Codex MCP connector and
// emits narrowly validated attachment evidence to the session manager.
package codexproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultMaximumLine = 1 << 20
	maximumAllowedLine = 4 << 20
	maximumPendingRPC  = 4096
	defaultDrain       = 2 * time.Second
)

const (
	BindingEnvironment   = "TEAMUP_SESSION_MANAGER_BINDING_ID"
	EvidenceEnvironment  = "TEAMUP_SESSION_MANAGER_EVIDENCE_SOCKET"
	LifecycleEnvironment = EvidenceEnvironment
)

// Options configures one binding-scoped proxy process. BindingID correlates
// evidence but grants no authority. The expected native thread is armed later
// on the private evidence listener, after thread/start returns it.
type Options struct {
	ConnectorExecutable string
	ConnectorArgs       []string
	Directory           string
	Environment         []string
	BindingID           string
	EvidenceSocket      string
	MaximumLineBytes    int
	DrainTimeout        time.Duration
	// Diagnostics receives the connector's stderr; nil means os.Stderr.
	Diagnostics io.Writer
}

// Run launches the public connector directly, forwards bounded newline-
// delimited JSON-RPC, and exits with it. Run consumes and may close input while
// shutting down so a blocked reader cannot orphan the owned process tree.
func Run(ctx context.Context, input io.Reader, output io.Writer, options Options) error {
	if ctx == nil {
		return errors.New("proxy context is required")
	}
	if err := validateOptions(options, input, output); err != nil {
		return err
	}
	if options.MaximumLineBytes == 0 {
		options.MaximumLineBytes = defaultMaximumLine
	}
	if options.DrainTimeout == 0 {
		options.DrainTimeout = defaultDrain
	}
	lifecycle, fenced, err := connectLifecycle(ctx, options.EvidenceSocket, options.BindingID)
	if err != nil {
		return err
	}
	if fenced {
		return nil
	}
	defer lifecycle.close()

	command := exec.Command(options.ConnectorExecutable, options.ConnectorArgs...)
	command.Dir = options.Directory
	if len(options.Environment) > 0 {
		command.Env = append([]string(nil), options.Environment...)
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	childInput, err := command.StdinPipe()
	if err != nil {
		return errors.New("open connector stdin")
	}
	childOutput, err := command.StdoutPipe()
	if err != nil {
		return errors.New("open connector stdout")
	}
	// Decision: the connector's stderr goes to this proxy's own stderr, which
	// the harness collects as MCP server stderr. Serves: a failed wake-up's
	// diagnostic and opt-in TEAMUP_WAKE_TRACE records reach a log instead of
	// vanishing. Evidence: Claude Code 2.1.x and Codex 0.162.1 both kept
	// draining 256 KiB of MCP server stderr at startup and after tools/list
	// (2026-10-14, fake API, no model). Alternative: discard it, which kept
	// wake failures silent. Cost: diagnostics land in the harness's MCP log;
	// a harness that stopped draining would stall the connector's writes.
	command.Stderr = options.Diagnostics
	if command.Stderr == nil {
		command.Stderr = os.Stderr
	}
	if err := command.Start(); err != nil {
		return errors.New("start connector")
	}

	observer := newObserver(options.BindingID)
	inputResult := make(chan error, 1)
	outputResult := make(chan error, 1)
	waitResult := make(chan error, 1)
	go func() {
		err := forwardRequests(input, childInput, options.MaximumLineBytes, observer)
		_ = childInput.Close()
		inputResult <- err
	}()
	go func() {
		outputResult <- forwardResponses(ctx, childOutput, output, options.MaximumLineBytes, lifecycle, observer)
	}()
	go func() { waitResult <- command.Wait() }()

	firstInput, firstOutput, firstWait := false, false, false
	managerDrain := false
	var inputErr, outputErr, waitErr, lifecycleErr error
	select {
	case inputErr = <-inputResult:
		firstInput = true
	case outputErr = <-outputResult:
		firstOutput = true
	case waitErr = <-waitResult:
		firstWait = true
	case <-lifecycle.drain:
		managerDrain = true
	case lifecycleErr = <-lifecycle.lost:
	case <-ctx.Done():
		inputErr = ctx.Err()
	}

	_ = childInput.Close()
	closeReader(input)
	termSent := false
	if managerDrain || (firstInput && inputErr == nil) {
		// Client EOF is the graceful MCP shutdown boundary. Give the connector
		// time to flush its final response before signalling it.
	} else if !firstWait && command.Process != nil {
		_ = syscall.Kill(-command.Process.Pid, syscall.SIGTERM)
		termSent = true
	}
	timer := time.NewTimer(options.DrainTimeout)
	defer timer.Stop()
	for !(firstOutput && firstWait) {
		select {
		case err := <-outputResult:
			if !firstOutput {
				firstOutput, outputErr = true, err
			}
		case err := <-waitResult:
			if !firstWait {
				firstWait, waitErr = true, err
			}
		case <-timer.C:
			if !termSent && command.Process != nil {
				_ = syscall.Kill(-command.Process.Pid, syscall.SIGTERM)
				termSent = true
				timer.Reset(options.DrainTimeout)
				continue
			}
			if command.Process != nil {
				_ = syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
			}
			killTimer := time.NewTimer(options.DrainTimeout)
			for !(firstOutput && firstWait) {
				select {
				case err := <-outputResult:
					if !firstOutput {
						firstOutput, outputErr = true, err
					}
				case err := <-waitResult:
					if !firstWait {
						firstWait, waitErr = true, err
					}
				case <-killTimer.C:
					return errors.New("connector did not stop after kill")
				}
			}
			killTimer.Stop()
		}
	}
	if managerDrain {
		graceful := waitErr == nil && outputErr == nil
		ackCtx, cancelAck := context.WithTimeout(context.Background(), options.DrainTimeout)
		ackErr := lifecycle.acknowledgeDrain(ackCtx, graceful)
		cancelAck()
		if ackErr != nil {
			return ackErr
		}
		if !graceful {
			return errors.New("connector required forced drain")
		}
		return nil
	}
	if lifecycleErr != nil {
		return errors.New("proxy lifecycle connection ended")
	}

	if inputErr != nil && !errors.Is(inputErr, context.Canceled) && !errors.Is(inputErr, context.DeadlineExceeded) {
		return inputErr
	}
	if outputErr != nil && !(firstWait && errors.Is(outputErr, os.ErrClosed)) {
		return outputErr
	}
	if inputErr != nil {
		return inputErr
	}
	if waitErr != nil {
		return errors.New("connector exited unsuccessfully")
	}
	return nil
}

func validateOptions(options Options, input io.Reader, output io.Writer) error {
	if input == nil || output == nil || options.ConnectorExecutable == "" {
		return errors.New("connector executable and proxy streams are required")
	}
	if options.Directory != "" && (!filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory) {
		return errors.New("connector directory must be canonical and absolute")
	}
	if !bindingIDPattern.MatchString(options.BindingID) {
		return errors.New("invalid binding correlation")
	}
	if !filepath.IsAbs(options.EvidenceSocket) || filepath.Clean(options.EvidenceSocket) != options.EvidenceSocket {
		return errors.New("evidence socket path must be canonical and absolute")
	}
	if options.MaximumLineBytes < 0 || options.MaximumLineBytes > maximumAllowedLine {
		return errors.New("invalid maximum JSON-RPC line size")
	}
	if options.DrainTimeout < 0 || options.DrainTimeout > 30*time.Second {
		return errors.New("invalid proxy drain timeout")
	}
	return nil
}

func forwardRequests(input io.Reader, child io.Writer, maximum int, observer *rpcObserver) error {
	return scanLines(input, maximum, func(line []byte) error {
		observer.request(line)
		return writeLine(child, line)
	})
}

func forwardResponses(ctx context.Context, child io.Reader, output io.Writer, maximum int, lifecycle *lifecycleClient, observer *rpcObserver) error {
	return scanLines(child, maximum, func(line []byte) error {
		evidence, emit := observer.response(line)
		if err := writeLine(output, line); err != nil {
			return err
		}
		if emit {
			delivered, err := lifecycle.emitEvidence(ctx, evidence)
			if err != nil {
				return err
			}
			if delivered {
				observer.completeEvidence()
			}
		}
		return nil
	})
}

func scanLines(reader io.Reader, maximum int, visit func([]byte) error) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), maximum)
	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		if err := visit(line); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("bounded JSON-RPC stream failed: %w", err)
	}
	return nil
}

func writeLine(writer io.Writer, line []byte) error {
	data := make([]byte, len(line)+1)
	copy(data, line)
	data[len(line)] = '\n'
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return errors.New("forward JSON-RPC line")
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}

func closeReader(reader io.Reader) {
	if closer, ok := reader.(io.Closer); ok {
		_ = closer.Close()
	}
}

type rpcObserver struct {
	mu        sync.Mutex
	pending   map[string]bool
	bindingID string
	complete  bool
}

func newObserver(bindingID string) *rpcObserver {
	return &rpcObserver{pending: make(map[string]bool), bindingID: bindingID}
}

func (observer *rpcObserver) request(line []byte) {
	var request struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &request) != nil || request.JSONRPC != "2.0" || request.Method == "" {
		return
	}
	key, ok := rpcIDKey(request.ID)
	if !ok {
		return
	}
	attach := request.Method == "tools/call" && request.Params.Name == "attach"
	observer.mu.Lock()
	if _, duplicate := observer.pending[key]; duplicate {
		observer.pending[key] = false
	} else if len(observer.pending) >= maximumPendingRPC {
		// Forwarding stays transparent, but a saturated observer records no new
		// candidate. The manager will time out rather than accept weak evidence.
	} else {
		observer.pending[key] = attach
	}
	observer.mu.Unlock()
}

func (observer *rpcObserver) response(line []byte) (AttachEvidence, bool) {
	var response struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
		Method  string          `json:"method"`
	}
	if json.Unmarshal(line, &response) != nil || response.Method != "" {
		return AttachEvidence{}, false
	}
	key, ok := rpcIDKey(response.ID)
	if !ok {
		return AttachEvidence{}, false
	}
	observer.mu.Lock()
	if observer.complete {
		observer.mu.Unlock()
		return AttachEvidence{}, false
	}
	attach, pending := observer.pending[key]
	if pending {
		delete(observer.pending, key)
	}
	observer.mu.Unlock()
	if !pending || !attach || response.JSONRPC != "2.0" || len(response.Result) == 0 || len(bytes.TrimSpace(response.Error)) != 0 {
		return AttachEvidence{}, false
	}
	var result struct {
		IsError           bool          `json:"isError"`
		StructuredContent attachReceipt `json:"structuredContent"`
		Content           []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(response.Result, &result) != nil || result.IsError {
		return AttachEvidence{}, false
	}
	receipt := result.StructuredContent
	// Connectors whose model-facing results are bounded text (Claude) carry
	// the receipt as the leading JSON value of the first text block; any
	// instruction updates follow it.
	if !receipt.Attached && len(result.Content) > 0 && result.Content[0].Type == "text" {
		receipt = attachReceipt{}
		if json.NewDecoder(strings.NewReader(result.Content[0].Text)).Decode(&receipt) != nil {
			return AttachEvidence{}, false
		}
	}
	if !receipt.Attached || !validMemberID(receipt.MemberID) || !threadIDPattern.MatchString(receipt.NativeSubject) {
		return AttachEvidence{}, false
	}
	return AttachEvidence{Version: lifecycleVersion, BindingID: observer.bindingID,
		MemberID: receipt.MemberID, NativeSubject: receipt.NativeSubject}, true
}

type attachReceipt struct {
	Attached      bool   `json:"attached"`
	MemberID      string `json:"member_id"`
	NativeSubject string `json:"native_subject"`
}

func (observer *rpcObserver) completeEvidence() {
	observer.mu.Lock()
	observer.complete = true
	observer.pending = make(map[string]bool)
	observer.mu.Unlock()
}

func rpcIDKey(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var value string
		if json.Unmarshal(trimmed, &value) != nil || len(value) > 256 {
			return "", false
		}
		return "s:" + value, true
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return "", false
	}
	number, ok := value.(json.Number)
	if !ok || len(number.String()) > 64 {
		return "", false
	}
	return "n:" + number.String(), true
}
