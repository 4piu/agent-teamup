// Package copilotbridge provides one credentialed, binding-scoped loopback
// Streamable HTTP MCP endpoint for a managed ACP session. The package retains
// its original name because Copilot was the first consumer; Cursor supplies
// separate immutable identity metadata to the same private bridge.
package copilotbridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maximumToolOutput = 24 << 20
	maximumToolError  = 512
)

type Options struct {
	TeamupExecutable string
	Directory        string
	Environment      []string
	ConnectorName    string
	DisplayName      string
}

type AttachEvidence struct {
	SessionID string `json:"native_subject"`
	MemberID  string `json:"member_id"`
}

type PromptController interface {
	Prompt(context.Context, string, string) (acp.PromptResult, error)
}

type streamFrame struct {
	Kind          string          `json:"kind"`
	ID            uint64          `json:"id,omitempty"`
	Method        string          `json:"method,omitempty"`
	Input         json.RawMessage `json:"input,omitempty"`
	Result        json.RawMessage `json:"result,omitempty"`
	Error         string          `json:"error,omitempty"`
	InputID       string          `json:"input_id,omitempty"`
	Text          string          `json:"text,omitempty"`
	Outcome       string          `json:"outcome,omitempty"`
	Code          string          `json:"code,omitempty"`
	Summary       string          `json:"summary,omitempty"`
	StopReason    string          `json:"stop_reason,omitempty"`
	MemberID      string          `json:"member_id,omitempty"`
	NativeSubject string          `json:"native_subject,omitempty"`
	Status        string          `json:"status,omitempty"`
	ObservedAt    string          `json:"observed_at,omitempty"`
	// ResultEnvelope tells the connector how this bridge re-wraps a tool
	// result, so it measures the result budget in that final encoding.
	ResultEnvelope *resultEnvelope `json:"result_envelope,omitempty"`
}

// resultEnvelope mirrors the connector's tool result envelope: an MCP tool
// result from this bridge's server, at the caller's protocol version.
type resultEnvelope struct {
	Kind            string `json:"kind"`
	ProtocolVersion string `json:"protocol_version,omitempty"`
	ServerName      string `json:"server_name"`
	ServerVersion   string `json:"server_version"`
}

type deliveryExecution struct {
	digest   [sha256.Size]byte
	done     chan struct{}
	response streamFrame
}

type Bridge struct {
	listener      net.Listener
	server        *http.Server
	token         string
	path          string
	teamup        string
	directory     string
	environment   []string
	connectorName string
	displayName   string
	mcpServer     mcp.Implementation

	recorder      turnlog.Recorder
	recordBinding string

	mu             sync.RWMutex
	sessionID      string
	attach         chan AttachEvidence
	done           chan struct{}
	serveErr       error
	holdErr        error
	hold           *exec.Cmd
	holdCancel     context.CancelFunc
	holdDone       chan struct{}
	holdInput      io.WriteCloser
	writeMu        sync.Mutex
	rpcMu          sync.Mutex
	nextRPC        uint64
	pending        map[uint64]chan streamFrame
	controller     PromptController
	managedContext *teamup.ManagedContext
	deliveryMu     sync.Mutex
	deliveries     map[string]*deliveryExecution
	draining       bool
	drained        bool
	admitted       int
	admissionsIdle chan struct{}
	closeOnce      sync.Once
	statusOnce     sync.Once
}

type emptyInput struct{}

type readInstructionsInput struct {
	Room           bool   `json:"room,omitempty" jsonschema:"read the whole room-wide instructions; exclusive with channel fields"`
	ChannelID      string `json:"channel_id,omitempty"`
	Revision       *int64 `json:"revision,omitempty"`
	AfterChannelID string `json:"after_channel_id,omitempty"`
}

// leaveInput, leaveDescription and leaveKeyPattern mirror the core connector
// contract for leave. The plugin cannot import core internals; the core
// re-validates the forwarded input on its one-call path.
type leaveInput struct {
	IdempotencyKey string `json:"idempotency_key" jsonschema:"a new key for this irreversible leave request; reuse only for the identical request"`
}

const leaveDescription = "Permanently leave Teamup as this membership. History remains; ordinary room access ends immediately. Use a new idempotency_key. A lost response leaves the request outcome unconfirmed."

var (
	leaveKeyPattern    = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,128}$`)
	errInvalidLeaveKey = errors.New("idempotency_key must be 1-128 of A-Z a-z 0-9 . _ ~ -")
)

type historyInput struct {
	AfterSequence      *int64 `json:"after_sequence,omitempty"`
	AtOrBeforeSequence *int64 `json:"at_or_before_sequence,omitempty"`
	Limit              int    `json:"limit,omitempty"`
	ChannelID          string `json:"channel_id,omitempty"`
	SenderMemberID     string `json:"sender_member_id,omitempty"`
	RecipientMemberID  string `json:"recipient_member_id,omitempty"`
	ReplyToMessageID   string `json:"reply_to_message_id,omitempty"`
}
type inboxInput struct {
	AfterSequence int64  `json:"after_sequence,omitempty" jsonschema:"read unread entries after this project sequence; omit to start at the oldest unread entry"`
	ChannelID     string `json:"channel_id,omitempty" jsonschema:"optional full channel ID; excludes private notices"`
	Limit         int    `json:"limit,omitempty" jsonschema:"maximum raw entries from 1 through 100; the result may contain fewer to fit its byte budget"`
}
type messageInput struct {
	ID string `json:"id" jsonschema:"full msg_ or private ntc_ ID; read this one item whole, including its read state"`
}
type sendInput struct {
	IdempotencyKey     string              `json:"idempotency_key"`
	ChannelID          string              `json:"channel_id"`
	RecipientMemberIDs []string            `json:"recipient_member_ids"`
	Text               string              `json:"text"`
	Format             string              `json:"format,omitempty"`
	Priority           string              `json:"priority,omitempty"`
	ReplyToMessageID   string              `json:"reply_to_message_id,omitempty"`
	ReplyBy            *string             `json:"reply_by,omitempty"`
	ReplyWithinMS      *int64              `json:"reply_within_ms,omitempty"`
	AttachmentPaths    []string            `json:"attachment_paths,omitempty" jsonschema:"Absolute paths of files to attach, in order; text may then be empty. Each file is at most the project's max_attachment_bytes and a message carries at most max_message_attachments. A retry with the same idempotency_key must attach the same unchanged files."`
	QuestionBatch      *questionBatchInput `json:"question_batch,omitempty" jsonschema:"optional questions for one recipient, answered all at once with question_batch_submit; the questions share max_message_bytes with the text"`
	Mentions           mentionInputs       `json:"mentions,omitempty" jsonschema:"optional mentions: for each @member or #channel you address or refer to in text, the mention's exact text and the member_id or channel_id it names, plus occurrence when the same text appears more than once"`
}
type acknowledgeInput struct {
	IDs []string `json:"ids" jsonschema:"1 to 100 msg_ or ntc_ IDs actually handled; never a page cursor or a sequence range"`
}

func Listen(parent context.Context, options Options) (*Bridge, error) {
	if parent == nil || !filepath.IsAbs(options.TeamupExecutable) || filepath.Clean(options.TeamupExecutable) != options.TeamupExecutable {
		return nil, errors.New("absolute Teamup executable and context are required")
	}
	if !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return nil, errors.New("canonical absolute project directory is required")
	}
	if options.ConnectorName == "" {
		options.ConnectorName = "copilot"
	}
	if options.DisplayName == "" {
		options.DisplayName = "Copilot"
	}
	managedHarnesses := map[string]string{
		"copilot": "Copilot",
		"cursor":  "Cursor",
		"grok":    "Grok Build",
		"kimi":    "Kimi Code",
		"qwen":    "Qwen Code",
	}
	if managedHarnesses[options.ConnectorName] != options.DisplayName {
		return nil, errors.New("managed ACP bridge harness is invalid")
	}
	info, err := os.Stat(options.TeamupExecutable)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return nil, errors.New("Teamup executable is not an executable regular file")
	}
	token, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	pathToken, err := randomToken(18)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	bridge := &Bridge{
		listener: listener, token: token, path: "/mcp/" + pathToken,
		teamup: options.TeamupExecutable, directory: options.Directory,
		environment: append([]string(nil), options.Environment...), connectorName: options.ConnectorName, displayName: options.DisplayName,
		attach: make(chan AttachEvidence, 1), done: make(chan struct{}), holdDone: make(chan struct{}), pending: make(map[uint64]chan streamFrame), deliveries: make(map[string]*deliveryExecution),
	}
	bridge.mcpServer = mcp.Implementation{Name: "teamup-" + options.ConnectorName + "-managed", Version: "1"}
	implementation := bridge.mcpServer
	mcpServer := mcp.NewServer(&implementation, nil)
	bridge.registerTools(mcpServer)
	// Copilot 1.0.86 sends the 2025-11-25 protocol marker on every HTTP
	// request. The SDK's stateful transport rejects that marker as a newer
	// per-request shape; stateless mode is sufficient because Teamup exposes
	// only request/response tools and owns binding state outside MCP sessions.
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, &mcp.StreamableHTTPOptions{Stateless: true})
	handler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != bridge.path || !bridge.authorized(request) {
			http.NotFound(writer, request)
			return
		}
		transport.ServeHTTP(writer, request)
	})
	bridge.server = &http.Server{Handler: handler, ReadHeaderTimeout: 2 * time.Second, IdleTimeout: 30 * time.Second}
	go func() {
		err := bridge.server.Serve(listener)
		if !errors.Is(err, http.ErrServerClosed) {
			bridge.mu.Lock()
			bridge.serveErr = err
			bridge.mu.Unlock()
		}
		close(bridge.done)
	}()
	go func() {
		select {
		case <-parent.Done():
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = bridge.Close(ctx)
		case <-bridge.done:
		}
	}()
	return bridge, nil
}

func (bridge *Bridge) MCPServer() acp.MCPServer {
	return acp.MCPServer{
		Type: "http", Name: "teamup",
		URL:     "http://" + bridge.listener.Addr().String() + bridge.path,
		Headers: []acp.HTTPHeader{{Name: "Authorization", Value: "Bearer " + bridge.token}},
	}
}

func (bridge *Bridge) SetManagedContext(value teamup.ManagedContext) error {
	if value.SessionHandle == "" || value.SubjectNamespace == "" || value.SubjectValue == "" || value.Owner.ControlMode != "managed" || value.Owner.BindingID == "" || value.Owner.AcquisitionID == "" || value.Owner.Revision < 1 {
		return errors.New("invalid managed ACP bootstrap context")
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.sessionID != "" {
		return errors.New("managed ACP bootstrap must be installed before binding")
	}
	bridge.managedContext = &value
	return nil
}

// SetRecorder makes the bridge write one turn record per native prompt, for
// the worker binding it serves.
func (bridge *Bridge) SetRecorder(recorder turnlog.Recorder, bindingID string) {
	bridge.mu.Lock()
	bridge.recorder, bridge.recordBinding = recorder, bindingID
	bridge.mu.Unlock()
}

func (bridge *Bridge) Bind(sessionID string, controller PromptController) error {
	bridge.mu.RLock()
	managed := bridge.managedContext
	bridge.mu.RUnlock()
	if managed == nil || managed.SubjectValue != sessionID {
		return errors.New("managed ACP acquisition is not armed for room attachment")
	}
	if !acp.ValidSessionID(sessionID) {
		return errors.New("exact managed ACP session ID is required")
	}
	if controller == nil {
		return errors.New("managed ACP prompt controller is required")
	}
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if bridge.sessionID != "" {
		return errors.New("managed ACP bridge is already bound")
	}
	select {
	case <-bridge.done:
		return errors.New("managed ACP bridge is closed")
	default:
	}
	if err := bridge.startHold(sessionID); err != nil {
		return err
	}
	bridge.sessionID, bridge.controller = sessionID, controller
	return nil
}

func (bridge *Bridge) AwaitAttach(ctx context.Context) (AttachEvidence, error) {
	select {
	case evidence := <-bridge.attach:
		return evidence, nil
	case <-bridge.done:
		return AttachEvidence{}, errors.New("managed ACP bridge closed before attachment")
	case <-ctx.Done():
		return AttachEvidence{}, ctx.Err()
	}
}

func (bridge *Bridge) EnableDeliveries() error {
	bridge.mu.RLock()
	bound := bridge.sessionID != "" && bridge.controller != nil
	bridge.mu.RUnlock()
	if !bound {
		return errors.New("managed ACP bridge is not bound")
	}
	if err := bridge.publishNativeStatus(); err != nil {
		return err
	}
	bridge.statusOnce.Do(func() { go bridge.observeNativeActivity() })
	return bridge.writeFrame(streamFrame{Kind: "delivery_enable"})
}

func (bridge *Bridge) publishNativeStatus() error {
	bridge.mu.RLock()
	controller := bridge.controller
	bridge.mu.RUnlock()
	status, observed := "unknown", ""
	closed := false
	if lifecycle, ok := controller.(interface{ Done() <-chan struct{} }); ok {
		select {
		case <-lifecycle.Done():
			closed = true
		default:
		}
	}
	if transport, ok := controller.(interface{ Faulted() <-chan struct{} }); ok {
		select {
		case <-transport.Faulted():
			closed = true
		default:
		}
	}
	if activity, ok := controller.(interface{ Idle() bool }); ok && !closed {
		status = "busy"
		if activity.Idle() {
			status = "idle"
		}
		observed = time.Now().UTC().Format(time.RFC3339Nano)
	}
	return bridge.writeFrame(streamFrame{Kind: "native_status", Status: status, ObservedAt: observed})
}

func (bridge *Bridge) Done() <-chan struct{} { return bridge.done }

// Drain fences new native executions and joins requests already admitted by
// this bridge. Unlike Close, it leaves the connector and receipt path alive.
// A timed-out drain remains fenced and can be explicitly retried.
func (bridge *Bridge) Drain(ctx context.Context) error {
	bridge.deliveryMu.Lock()
	bridge.draining = true
	if bridge.admitted == 0 {
		bridge.drained = true
	}
	idle := bridge.admissionsIdle
	bridge.deliveryMu.Unlock()
	if idle == nil {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (bridge *Bridge) finishDelivery() {
	bridge.deliveryMu.Lock()
	defer bridge.deliveryMu.Unlock()
	bridge.admitted--
	if bridge.admitted == 0 {
		if bridge.draining {
			bridge.drained = true
		}
		close(bridge.admissionsIdle)
	}
}

func (bridge *Bridge) startDelivery(ctx context.Context, frame streamFrame) {
	// Registration precedes goroutine scheduling, including its first native
	// idle-accounting operation. Drain cannot miss a not-yet-started goroutine.
	digest := sha256.Sum256([]byte(frame.Text))
	bridge.deliveryMu.Lock()
	execution := bridge.deliveries[frame.InputID]
	if execution != nil && execution.digest != digest {
		bridge.deliveryMu.Unlock()
		_ = bridge.writeFrame(streamFrame{Kind: "delivery_response", ID: frame.ID, InputID: frame.InputID, Outcome: "failed", Code: "delivery_conflict", Summary: "The delivery ID was already used for different prompt content; the conflicting prompt was not executed."})
		return
	}
	if execution == nil && bridge.draining {
		bridge.deliveryMu.Unlock()
		_ = bridge.writeFrame(streamFrame{Kind: "delivery_response", ID: frame.ID, InputID: frame.InputID, Outcome: "failed", Code: "native_not_executed", Summary: "The native controller is draining; the prompt was not executed."})
		return
	}
	if execution != nil && bridge.drained {
		// Every registered response writer has finished. Replay retained proof
		// synchronously rather than reopening the completed drain's work count.
		response := execution.response
		bridge.deliveryMu.Unlock()
		response.Kind, response.ID, response.InputID = "delivery_response", frame.ID, frame.InputID
		_ = bridge.writeFrame(response)
		return
	}
	first := execution == nil
	if first {
		execution = &deliveryExecution{digest: digest, done: make(chan struct{})}
		bridge.deliveries[frame.InputID] = execution
	}
	if bridge.admitted == 0 {
		bridge.admissionsIdle = make(chan struct{})
	}
	bridge.admitted++
	bridge.deliveryMu.Unlock()
	go func() {
		defer bridge.finishDelivery()
		response := bridge.settleDelivery(ctx, frame, execution, first)
		response.Kind, response.ID, response.InputID = "delivery_response", frame.ID, frame.InputID
		_ = bridge.writeFrame(response)
	}()
}

// retryable reports whether an execution ended in a busy answer: nothing was
// sent, so the same input may be tried again.
func retryable(execution *deliveryExecution) bool {
	select {
	case <-execution.done:
		return execution.response.Outcome == "failed" && execution.response.Code == "native_busy"
	default:
		return false
	}
}

// DirectRefusal says why SubmitDirect did not start a prompt.
type DirectRefusal struct{ Code, Summary string }

func (r *DirectRefusal) Error() string { return r.Code + ": " + r.Summary }

// PromptOpen reports whether a delivery's prompt is open now: one has been
// registered and has not finished.
func (bridge *Bridge) PromptOpen() bool {
	bridge.deliveryMu.Lock()
	defer bridge.deliveryMu.Unlock()
	return bridge.admitted > 0
}

// SubmitDirect starts one prompt for the manager (a direct message) under its
// own input ID, through the same single-prompt path and drain accounting as a
// room delivery. It returns once the prompt is registered; the prompt runs to
// its result in the background and is recorded like any other. A repeat of an
// input already registered with the same text starts nothing.
func (bridge *Bridge) SubmitDirect(inputID, text string) error {
	digest := sha256.Sum256([]byte(text))
	bridge.deliveryMu.Lock()
	execution := bridge.deliveries[inputID]
	if execution != nil && retryable(execution) {
		// The earlier attempt was answered busy and sent nothing: this one is a
		// new attempt under the same input ID.
		delete(bridge.deliveries, inputID)
		execution = nil
	}
	switch {
	case execution != nil && execution.digest != digest:
		bridge.deliveryMu.Unlock()
		return &DirectRefusal{Code: "delivery_conflict", Summary: "the input ID was already used for different prompt content"}
	case execution != nil:
		bridge.deliveryMu.Unlock()
		return nil
	case bridge.draining:
		bridge.deliveryMu.Unlock()
		return &DirectRefusal{Code: "native_not_executed", Summary: "the native controller is draining"}
	}
	execution = &deliveryExecution{digest: digest, done: make(chan struct{})}
	bridge.deliveries[inputID] = execution
	if bridge.admitted == 0 {
		bridge.admissionsIdle = make(chan struct{})
	}
	bridge.admitted++
	bridge.deliveryMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-bridge.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	go func() {
		defer cancel()
		defer bridge.finishDelivery()
		bridge.settleDelivery(ctx, streamFrame{InputID: inputID, Text: text}, execution, true)
	}()
	return nil
}

func (bridge *Bridge) observeNativeActivity() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-bridge.holdDone:
			return
		case <-bridge.done:
			return
		case <-ticker.C:
			if err := bridge.publishNativeStatus(); err != nil {
				return
			}
		}
	}
}

func (bridge *Bridge) Close(ctx context.Context) error {
	// Forced cleanup also fences late buffered requests, but deliberately does
	// not await long native tasks. Graceful release must call Drain first.
	bridge.deliveryMu.Lock()
	bridge.draining = true
	bridge.deliveryMu.Unlock()
	bridge.closeOnce.Do(func() {
		bridge.mu.Lock()
		if bridge.holdInput != nil {
			_ = bridge.holdInput.Close()
		}
		bridge.mu.Unlock()
		_ = bridge.server.Shutdown(ctx)
	})
	select {
	case <-bridge.done:
		bridge.mu.RLock()
		holdStarted := bridge.hold != nil
		bridge.mu.RUnlock()
		if !holdStarted {
			bridge.mu.RLock()
			err := bridge.serveErr
			bridge.mu.RUnlock()
			return err
		}
		select {
		case <-bridge.holdDone:
		case <-ctx.Done():
			bridge.mu.RLock()
			if bridge.holdCancel != nil {
				bridge.holdCancel()
			}
			if bridge.hold != nil && bridge.hold.Process != nil {
				_ = syscall.Kill(-bridge.hold.Process.Pid, syscall.SIGKILL)
			}
			bridge.mu.RUnlock()
			return ctx.Err()
		}
		bridge.mu.RLock()
		err := errors.Join(bridge.serveErr, bridge.holdErr)
		bridge.mu.RUnlock()
		return err
	case <-ctx.Done():
		_ = bridge.server.Close()
		return ctx.Err()
	}
}

func (bridge *Bridge) startHold(sessionID string) error {
	holdCtx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(holdCtx, bridge.teamup, "connector", bridge.connectorName, "hold", "--session-id", sessionID)
	command.Dir = bridge.directory
	command.Env = replaceEnvironment(bridge.environment, "PWD", bridge.directory)
	encodedContext, err := json.Marshal(bridge.managedContext)
	if err != nil {
		cancel()
		return errors.New("encode private managed ACP bootstrap context")
	}
	command.Env = replaceEnvironment(command.Env, "TEAMUP_MANAGED_CONTEXT", string(encodedContext))
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdout, err := command.StdoutPipe()
	if err != nil {
		cancel()
		return err
	}
	stdin, err := command.StdinPipe()
	if err != nil {
		cancel()
		return err
	}
	var stderr boundedBuffer
	stderr.limit = maximumToolError
	command.Stderr = &stderr
	if err = command.Start(); err != nil {
		cancel()
		return err
	}
	bridge.hold, bridge.holdCancel, bridge.holdInput = command, cancel, stdin
	reader := bufio.NewReader(stdout)
	ready := make(chan error, 1)
	go func() {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil {
			ready <- errors.New("managed ACP presence exited before readiness")
			return
		}
		var frame streamFrame
		if len(line) > 64<<10 || json.Unmarshal(line, &frame) != nil || frame.Kind != "ready" || frame.NativeSubject != sessionID || frame.MemberID == "" {
			ready <- errors.New("managed ACP presence returned invalid identity evidence")
			return
		}
		ready <- nil
	}()
	select {
	case err = <-ready:
	case <-time.After(10 * time.Second):
		err = errors.New("managed ACP presence readiness timed out")
	}
	if err != nil {
		cancel()
		_ = command.Wait()
		close(bridge.holdDone)
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			return fmt.Errorf("%w: %s", err, message)
		}
		return err
	}
	go bridge.readHold(holdCtx, reader)
	go func() {
		waitErr := command.Wait()
		bridge.mu.Lock()
		if holdCtx.Err() == nil && waitErr != nil {
			bridge.holdErr = fmt.Errorf("managed ACP presence stopped: %w", waitErr)
		}
		bridge.mu.Unlock()
		close(bridge.holdDone)
		_ = bridge.server.Close()
	}()
	return nil
}

func (bridge *Bridge) readHold(ctx context.Context, reader *bufio.Reader) {
	protocolFailure := false
	defer func() {
		if !protocolFailure {
			return
		}
		bridge.mu.RLock()
		cancel := bridge.holdCancel
		bridge.mu.RUnlock()
		if cancel != nil {
			cancel()
		}
	}()
	for {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil {
			protocolFailure = !errors.Is(readErr, io.EOF) || len(line) != 0
			return
		}
		var frame streamFrame
		if json.Unmarshal(line, &frame) != nil || frame.ID == 0 {
			protocolFailure = true
			return
		}
		switch frame.Kind {
		case "tool_response":
			if len(frame.Result) > maximumToolOutput || len(frame.Error) > maximumToolError {
				protocolFailure = true
				return
			}
			bridge.rpcMu.Lock()
			response := bridge.pending[frame.ID]
			bridge.rpcMu.Unlock()
			if response == nil {
				continue
			}
			select {
			case response <- frame:
			default:
			}
		case "delivery_request":
			if frame.InputID == "" || len(frame.InputID) > 128 || frame.Text == "" {
				_ = bridge.writeFrame(streamFrame{Kind: "delivery_response", ID: frame.ID, Outcome: "failed", Code: "invalid_request", Summary: "The private " + bridge.displayName + " prompt request was invalid."})
				continue
			}
			bridge.startDelivery(ctx, frame)
		default:
			protocolFailure = true
			return
		}
	}
}

func (bridge *Bridge) settleDelivery(ctx context.Context, request streamFrame, execution *deliveryExecution, first bool) streamFrame {
	if !first {
		select {
		case <-execution.done:
			bridge.deliveryMu.Lock()
			response := execution.response
			bridge.deliveryMu.Unlock()
			return response
		case <-ctx.Done():
			return streamFrame{Outcome: "outcome_unknown", Code: "native_result_unknown", Summary: bridge.displayName + " prompt execution did not produce a terminal result before the bridge stopped."}
		}
	}

	turnID := bridge.recordSubmission(ctx, request)
	bridge.recordStart(ctx, turnID)
	response, result, promptErr := bridge.runPrompt(ctx, request.Text)
	bridge.recordOutcome(ctx, turnID, response, result, promptErr)
	bridge.deliveryMu.Lock()
	execution.response = response
	close(execution.done)
	bridge.deliveryMu.Unlock()
	return response
}

func (bridge *Bridge) executePrompt(ctx context.Context, text string) streamFrame {
	response, _, _ := bridge.runPrompt(ctx, text)
	return response
}

// recordSubmission writes the turn record before the native call. Recording
// never changes the delivery.
func (bridge *Bridge) recordSubmission(ctx context.Context, request streamFrame) string {
	bridge.mu.RLock()
	recorder, binding, sessionID := bridge.recorder, bridge.recordBinding, bridge.sessionID
	bridge.mu.RUnlock()
	if recorder == nil || binding == "" || sessionID == "" {
		return ""
	}
	digest, size := turnlog.Digest(request.Text)
	turnID, err := recorder.Submit(ctx, turnlog.Submission{
		BindingID: binding, NativeSessionID: sessionID, Trigger: turnlog.TriggerWake,
		NativeInputID: request.InputID, NativeKey: request.InputID, TextSHA256: digest, TextBytes: size,
	})
	if err != nil {
		return ""
	}
	return turnID
}

// recordStart marks the turn running just before the prompt is sent: ACP
// runs one prompt at a time, so the prompt in flight is the active turn.
func (bridge *Bridge) recordStart(ctx context.Context, turnID string) {
	bridge.mu.RLock()
	recorder := bridge.recorder
	bridge.mu.RUnlock()
	if recorder != nil && turnID != "" {
		_ = recorder.Started(context.WithoutCancel(ctx), turnID, time.Now())
	}
}

// recordOutcome settles the turn record from the prompt's own answer. Copilot
// returns the terminal result in-line, so a result ends the turn at once.
func (bridge *Bridge) recordOutcome(ctx context.Context, turnID string, response streamFrame, result acp.PromptResult, promptErr error) {
	bridge.mu.RLock()
	recorder := bridge.recorder
	bridge.mu.RUnlock()
	if recorder == nil || turnID == "" {
		return
	}
	persist := context.WithoutCancel(ctx)
	now := time.Now()
	if promptErr != nil {
		native, ok := acp.AsControllerError(promptErr)
		switch {
		case !ok:
			_ = recorder.Uncertain(persist, turnID, promptErr.Error())
		case native.DefiniteNoEffect && !native.OutcomeUnknown:
			_ = recorder.Reject(persist, turnID, response.Code)
		case native.Kind == acp.ErrorRemote:
			// Copilot answered the prompt: it was taken, and refused by the agent.
			_ = recorder.Admit(persist, turnID, "", time.Time{})
			_ = recorder.End(persist, turnID, turnlog.Terminal{Disposition: turnlog.Failed, NativeTerminal: "jsonrpc_error", Error: native.Message, At: now})
		case native.Kind == acp.ErrorTimeout:
			_ = recorder.End(persist, turnID, turnlog.Terminal{Disposition: turnlog.TimedOut, Error: native.Message, At: now})
		case native.Kind == acp.ErrorTransport:
			_ = recorder.End(persist, turnID, turnlog.Terminal{Disposition: turnlog.ConnectionLost, Error: native.Message, At: now})
		default:
			_ = recorder.Uncertain(persist, turnID, native.Message)
		}
		return
	}
	if response.Outcome == "failed" {
		_ = recorder.Reject(persist, turnID, response.Code)
		return
	}
	if result.StopReason == "" {
		_ = recorder.Uncertain(persist, turnID, response.Code)
		return
	}
	teamupCancel, deadline := result.CancelRequested == "explicit", result.CancelRequested == "deadline"
	switch {
	case deadline:
		_ = recorder.ControlTurn(persist, turnID, turnlog.ControlDeadlineCancel, "requested")
	case teamupCancel:
		_ = recorder.ControlTurn(persist, turnID, turnlog.ControlCancel, "requested")
	}
	// A result is the harness taking the prompt: the definite admission.
	_ = recorder.Admit(persist, turnID, "", time.Time{})
	disposition, native := turnlog.FromACP(result.StopReason, teamupCancel, deadline)
	_ = recorder.End(persist, turnID, turnlog.Terminal{Disposition: disposition, NativeTerminal: native, At: now})
}

func (bridge *Bridge) runPrompt(ctx context.Context, text string) (streamFrame, acp.PromptResult, error) {
	bridge.mu.RLock()
	controller, sessionID := bridge.controller, bridge.sessionID
	bridge.mu.RUnlock()
	response := streamFrame{}
	if controller == nil || sessionID == "" {
		response.Outcome, response.Code, response.Summary = "failed", "native_not_executed", "The "+bridge.displayName+" controller was unavailable before prompt execution."
		return response, acp.PromptResult{}, nil
	}
	result, err := controller.Prompt(ctx, sessionID, text)
	_ = bridge.publishNativeStatus()
	if err != nil {
		if native, ok := acp.AsControllerError(err); ok && native.DefiniteNoEffect && !native.OutcomeUnknown {
			response.Outcome, response.Code, response.Summary = "failed", "native_not_executed", bridge.displayName+" rejected the prompt before native execution."
			// ACP runs one prompt at a time: a second one is refused before it is
			// sent, which is a busy answer, not a failure.
			if strings.Contains(native.Message, "unresolved prompt task") {
				response.Code = "native_busy"
			}
		} else {
			response.Outcome, response.Code, response.Summary = "outcome_unknown", "native_result_unknown", bridge.displayName+" may have accepted the prompt, but its terminal result was not observed."
		}
	} else if result.SessionID != sessionID || result.StopReason == "" {
		response.Outcome, response.Code, response.Summary = "outcome_unknown", "native_result_unknown", bridge.displayName+" returned a mismatched prompt result."
	} else if result.StopReason == "cancelled" {
		response.Outcome, response.Code, response.Summary = "outcome_unknown", "native_prompt_cancelled", bridge.displayName+" cancelled the prompt after native execution may have begun; completion is not claimed."
	} else {
		response.Outcome, response.StopReason = "succeeded", result.StopReason
	}
	return response, result, err
}

func (bridge *Bridge) writeFrame(frame streamFrame) error {
	encoded, err := json.Marshal(frame)
	if err != nil || len(encoded)+1 > maximumToolOutput {
		return errors.New("managed ACP stream frame is invalid")
	}
	encoded = append(encoded, '\n')
	bridge.writeMu.Lock()
	defer bridge.writeMu.Unlock()
	bridge.mu.RLock()
	stdin := bridge.holdInput
	bridge.mu.RUnlock()
	if stdin == nil {
		return errors.New("managed ACP connector is unavailable")
	}
	_, err = stdin.Write(encoded)
	return err
}

func (bridge *Bridge) authorized(request *http.Request) bool {
	host, port, err := net.SplitHostPort(request.Host)
	if err != nil || host != "127.0.0.1" || port == "" {
		return false
	}
	remoteHost, _, err := net.SplitHostPort(request.RemoteAddr)
	if err != nil || remoteHost != "127.0.0.1" {
		return false
	}
	wanted := "Bearer " + bridge.token
	provided := request.Header.Get("Authorization")
	return len(provided) == len(wanted) && subtle.ConstantTimeCompare([]byte(provided), []byte(wanted)) == 1
}

func (bridge *Bridge) registerTools(server *mcp.Server) {
	addTool[emptyInput](bridge, server, "status", "Attach this exact managed "+bridge.displayName+" conversation and report its Teamup identity and context.")
	addTool[readInstructionsInput](bridge, server, "read_instructions", "Read whole room instructions with room:true (exclusive with channel fields), or assigned channel instructions. Follow after_channel_id for channel pages. Instructions are never truncated.")
	addTool[emptyInput](bridge, server, "room_snapshot", "Read current Teamup members, channels, cohorts, instructions, presence, and inbox cursor. A member's presence says whether it is connected; its activity is the last observed state, with observed_at when that was observed (not how long it has lasted) and historical marking an earlier session's observation; unknown without observed_at means nothing was reported yet. runtime summarizes an agent's model, context use, limit windows, branch, running subagents, compaction and title, each with its own observed_at and historical.")
	addTool[historyInput](bridge, server, "history", "Read bounded Teamup room history. Reading history never acknowledges an inbox entry.")
	addTool[inboxInput](bridge, server, "inbox", "Read this member's unread messages and private notices, oldest first. Follow after_sequence for entries withheld by the result budget; optional channel_id excludes notices. Reading never acknowledges. An item with complete:true already contains its whole body: skip message for it and use message only for incomplete items. After replying or taking the action that handles one or more items, batch-acknowledge exactly those handled IDs in the same model response. Never acknowledge unhandled work.")
	addTool[messageInput](bridge, server, "message", "Read one full message or this member's private notice by ID, with current read state. Whole content is returned even above a later-lowered result budget, marked oversized. Reading never acknowledges.")
	addTool[sendInput](bridge, server, "send", "Send text, and optionally files by absolute path (text may then be empty), to explicit Teamup recipients. Returns when the server durably admits it, not when recipients read or act. Offline and paused recipients keep unread entries. priority defaults to normal; urgent requests a separate best-effort wake-up, while low waits for another wake/read or its due reminder. Reuse the exact idempotency_key and content after an uncertain response. Success is silent; only a definite closing produces a private notice. Optional question_batch asks one recipient questions to answer with question_batch_submit; its answers come back to you as an ordinary reply. When you address or refer to a member or channel by @name or #name, add it to mentions with its ID, so that member's Mentions tab finds the message; readers always see the current name.")
	addTool[acknowledgeInput](bridge, server, "acknowledge", "Batch-acknowledge message or private-notice IDs after handling them, in the same model response as the reply or action that handled them. Never acknowledge unhandled work, a page cursor, skipped entry or sequence range. Reading never acknowledges. Repeating IDs preserves the first acknowledgment; closed and not_found are explicit outcomes, not acknowledgments.")
	addTool[leaveInput](bridge, server, "leave", leaveDescription)
	bridge.registerRoomAdminTools(server)
	bridge.registerReactionTools(server)
	bridge.registerQuestionBatchTools(server)
}

func addTool[Input any](bridge *Bridge, server *mcp.Server, method, description string) {
	tool := &mcp.Tool{Name: method, Description: description}
	if method == "send" {
		tool.InputSchema = sendToolSchema[Input]()
	}
	if method == "read_instructions" {
		tool.InputSchema = readInstructionsToolSchema()
	}
	mcp.AddTool(server, tool, func(ctx context.Context, request *mcp.CallToolRequest, input Input) (*mcp.CallToolResult, any, error) {
		if leave, ok := any(input).(leaveInput); ok && !leaveKeyPattern.MatchString(leave.IdempotencyKey) {
			return nil, nil, errInvalidLeaveKey
		}
		output, err := bridge.invoke(ctx, method, input, bridge.envelope(request))
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: toolText(output)}}}, nil, nil
	})
}

// Match the core selector exclusion before typed forwarding can erase empty
// companion keys. The plugin module cannot import the core's internal package.
func readInstructionsToolSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[readInstructionsInput](nil)
	if err != nil {
		panic(err) // fixed Go type
	}
	var enabled any = true
	schema.Not = &jsonschema.Schema{Required: []string{"room"}, Properties: map[string]*jsonschema.Schema{"room": {Const: &enabled}}, AnyOf: []*jsonschema.Schema{{Required: []string{"channel_id"}}, {Required: []string{"revision"}}, {Required: []string{"after_channel_id"}}}}
	return schema
}

// toolText presents a rendered text result (a JSON string) verbatim and any
// structured result as its JSON.
func toolText(output []byte) string {
	var text string
	if len(output) > 0 && output[0] == '"' && json.Unmarshal(output, &text) == nil {
		return text
	}
	return string(output)
}

// envelope describes the MCP result this server returns for request. The SDK
// adds the server identity to results at the caller's protocol version.
func (bridge *Bridge) envelope(request *mcp.CallToolRequest) *resultEnvelope {
	envelope := &resultEnvelope{Kind: "mcp", ServerName: bridge.mcpServer.Name, ServerVersion: bridge.mcpServer.Version}
	if request != nil && request.Params != nil {
		envelope.ProtocolVersion, _ = request.Params.Meta[mcp.MetaKeyProtocolVersion].(string)
	}
	return envelope
}

func (bridge *Bridge) invoke(ctx context.Context, method string, input any, envelope *resultEnvelope) ([]byte, error) {
	bridge.mu.RLock()
	sessionID := bridge.sessionID
	cancel := bridge.holdCancel
	bridge.mu.RUnlock()
	if sessionID == "" {
		return nil, errors.New("managed ACP bridge is not bound to a native session")
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	bridge.rpcMu.Lock()
	bridge.nextRPC++
	id := bridge.nextRPC
	response := make(chan streamFrame, 1)
	bridge.pending[id] = response
	bridge.rpcMu.Unlock()
	defer func() {
		bridge.rpcMu.Lock()
		delete(bridge.pending, id)
		bridge.rpcMu.Unlock()
	}()
	if err = bridge.writeFrame(streamFrame{Kind: "tool_request", ID: id, Method: method, Input: encoded, ResultEnvelope: envelope}); err != nil {
		return nil, errors.New("managed ACP connector request failed")
	}
	var frame streamFrame
	select {
	case frame = <-response:
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	case <-bridge.done:
		return nil, errors.New("managed ACP connector stopped")
	}
	if frame.ID != id || (len(frame.Result) == 0) == (frame.Error == "") {
		return nil, errors.New("managed ACP connector returned an invalid response")
	}
	if frame.Error != "" {
		return nil, errors.New(frame.Error)
	}
	output := []byte(frame.Result)
	if len(output) == 0 || len(output) > maximumToolOutput || !json.Valid(output) {
		return nil, errors.New("Teamup connector tool returned invalid JSON")
	}
	if method == "status" {
		memberID, ok := statusEvidence(output, sessionID)
		if !ok {
			return nil, errors.New("Teamup status returned mismatched attachment evidence")
		}
		select {
		case bridge.attach <- AttachEvidence{SessionID: sessionID, MemberID: memberID}:
		default:
		}
	}
	return output, nil
}

// oversizedReceiptMarker mirrors the core renderer's marker for a whole
// receipt above the result budget; the plugin cannot import core packages.
const oversizedReceiptMarker = "[oversized result: exceeds max_tool_result_bytes; returned whole]"

// statusEvidence reads the attachment evidence from a status result. The
// status receipt is one compact JSON line; instruction changes may follow it
// in the same text result.
func statusEvidence(output []byte, sessionID string) (string, bool) {
	var status struct {
		MemberID      string `json:"member_id"`
		NativeSubject string `json:"native_subject"`
		Attached      bool   `json:"attached"`
	}
	// A whole receipt above the result budget is prefixed by the shared
	// renderer's oversized marker line; the receipt is the next line.
	text := strings.TrimPrefix(toolText(output), oversizedReceiptMarker+"\n")
	receipt, _, _ := strings.Cut(text, "\n")
	if json.Unmarshal([]byte(receipt), &status) != nil || !status.Attached || status.MemberID == "" || status.NativeSubject != sessionID {
		return "", false
	}
	return status.MemberID, true
}

func randomToken(size int) (string, error) {
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func replaceEnvironment(base []string, name, value string) []string {
	result := make([]string, 0, len(base)+1)
	for _, current := range base {
		if strings.SplitN(current, "=", 2)[0] != name {
			result = append(result, current)
		}
	}
	return append(result, name+"="+value)
}

type boundedBuffer struct {
	mu    sync.Mutex
	data  []byte
	limit int
}

func (buffer *boundedBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	if remaining := buffer.limit - len(buffer.data); remaining > 0 {
		if len(value) < remaining {
			remaining = len(value)
		}
		buffer.data = append(buffer.data, value[:remaining]...)
	}
	return len(value), nil
}

func (buffer *boundedBuffer) Bytes() []byte {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return append([]byte(nil), buffer.data...)
}

func (buffer *boundedBuffer) String() string { return fmt.Sprintf("%s", buffer.Bytes()) }

var _ io.Writer = (*boundedBuffer)(nil)
