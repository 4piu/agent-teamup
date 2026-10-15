package claude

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
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/google/uuid"
)

const (
	driverProtocolVersion = 1
	driverMaximumFrame    = 24 << 10
	driverTimeout         = 30 * time.Second
	commandDomain         = "https://agent-teamup.local/claude-delivery-command/v1"
)

var (
	driverBindingPattern = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)
	driverInputPattern   = regexp.MustCompile(`^inp_[0-9abcdefghjkmnpqrstvwxyz]{26}$`)
	driverCommandNS      = uuid.NewSHA1(uuid.NameSpaceURL, []byte(commandDomain))
)

type DriverResponse struct {
	Version         int                           `json:"version"`
	InputID         string                        `json:"input_id,omitempty"`
	CommandUUID     string                        `json:"command_uuid,omitempty"`
	NativeSessionID string                        `json:"native_session_id,omitempty"`
	Outcome         string                        `json:"outcome"`
	Code            string                        `json:"code,omitempty"`
	Summary         string                        `json:"summary,omitempty"`
	ReceiptState    string                        `json:"receipt_state,omitempty"`
	ManagedContext  *connectorchat.ManagedContext `json:"managed_context,omitempty"`
	Status          string                        `json:"status,omitempty"`
	ObservedAt      string                        `json:"observed_at,omitempty"`
	// Runtime stays raw and is decoded per item by decodeDriverRuntime; the
	// keys above stay strict, so an older core refuses a response that has it.
	Runtime json.RawMessage `json:"runtime,omitempty"`
}

type DriverError struct {
	Operation        string
	DefiniteNoEffect bool
	OutcomeUnknown   bool
	Cause            error
}

func (err *DriverError) Error() string { return fmt.Sprintf("Claude driver %s failed", err.Operation) }
func (err *DriverError) Unwrap() error { return err.Cause }

// DriverClient invokes one manager-owned native controller through its
// binding-scoped private socket. A client instance carries no retry loop; the
// caller submits one immutable input request; receipt loss does not authorize
// another native call.
type DriverClient struct {
	socketPath string
	bindingID  string
	sessionID  string
}

func NewDriverClient(socketPath, bindingID, sessionID string) (*DriverClient, error) {
	if !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath || !driverBindingPattern.MatchString(bindingID) {
		return nil, errors.New("canonical driver socket and binding are required")
	}
	canonical, err := canonicalSubject(sessionID)
	if err != nil || canonical != sessionID {
		return nil, errors.New("canonical Claude session is required")
	}
	return &DriverClient{socketPath: socketPath, bindingID: bindingID, sessionID: sessionID}, nil
}

func (client *DriverClient) Execute(ctx context.Context, inputID, text string) (DriverResponse, error) {
	command, err := driverCommandUUID(client.sessionID, inputID)
	if err != nil || len(text) == 0 {
		return DriverResponse{}, &DriverError{Operation: "validate", DefiniteNoEffect: true, Cause: errors.New("invalid immutable delivery input")}
	}
	if err = validateDriverSocket(client.socketPath); err != nil {
		return DriverResponse{}, &DriverError{Operation: "connect", DefiniteNoEffect: true, Cause: err}
	}
	request := struct {
		Version         int    `json:"version"`
		BindingID       string `json:"binding_id"`
		NativeSessionID string `json:"native_session_id"`
		InputID         string `json:"input_id"`
		CommandUUID     string `json:"command_uuid"`
		Text            string `json:"text"`
	}{driverProtocolVersion, client.bindingID, client.sessionID, inputID, command, text}
	response, err := client.roundTrip(ctx, request)
	if err != nil {
		return DriverResponse{}, err
	}
	if err = validateDriverResponse(response, inputID, command, client.sessionID); err != nil {
		return DriverResponse{}, effectError("validate-response", true, err)
	}
	return response, nil
}

func (client *DriverClient) roundTrip(ctx context.Context, request any) (DriverResponse, error) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return DriverResponse{}, &DriverError{Operation: "encode", DefiniteNoEffect: true, Cause: errors.New("invalid bounded driver request")}
	}
	encoded = append(encoded, '\n')

	dialer := net.Dialer{}
	connection, err := dialer.DialContext(ctx, "unix", client.socketPath)
	if err != nil {
		return DriverResponse{}, &DriverError{Operation: "connect", DefiniteNoEffect: true, Cause: err}
	}
	defer connection.Close()
	stopCancellation := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stopCancellation()
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		return DriverResponse{}, &DriverError{Operation: "connect", DefiniteNoEffect: true, Cause: errors.New("driver connection is not Unix")}
	}
	if err = validateDriverPeerUID(unixConnection); err != nil {
		return DriverResponse{}, &DriverError{Operation: "authenticate", DefiniteNoEffect: true, Cause: err}
	}
	deadline := time.Now().Add(driverTimeout)
	if value, present := ctx.Deadline(); present && value.Before(deadline) {
		deadline = value
	}
	if err = unixConnection.SetDeadline(deadline); err != nil {
		return DriverResponse{}, &DriverError{Operation: "deadline", DefiniteNoEffect: true, Cause: err}
	}
	written := 0
	for written < len(encoded) {
		count, writeErr := unixConnection.Write(encoded[written:])
		written += count
		if writeErr != nil || count == 0 {
			if writeErr == nil {
				writeErr = io.ErrShortWrite
			}
			return DriverResponse{}, effectError("write", written > 0, writeErr)
		}
	}
	var response DriverResponse
	if err = readDriverFrame(bufio.NewReaderSize(unixConnection, driverMaximumFrame+1), &response); err != nil {
		return DriverResponse{}, effectError("read", true, err)
	}
	return response, nil
}

func (client *DriverClient) ManagedBootstrapContext(ctx context.Context) (connectorchat.ManagedContext, error) {
	response, err := client.roundTrip(ctx, map[string]any{"version": driverProtocolVersion, "method": "managed-context", "binding_id": client.bindingID, "native_session_id": client.sessionID, "input_id": "", "command_uuid": "", "text": ""})
	if err != nil {
		return connectorchat.ManagedContext{}, err
	}
	if response.Version != driverProtocolVersion || response.NativeSessionID != client.sessionID || response.Outcome != "succeeded" || response.ManagedContext == nil || response.InputID != "" || response.CommandUUID != "" || response.Code != "" || response.Summary != "" || response.ReceiptState != "" || response.Status != "" || response.ObservedAt != "" || len(response.Runtime) != 0 || response.ManagedContext.Owner.BindingID != client.bindingID {
		return connectorchat.ManagedContext{}, errors.New("managed Claude acquisition is not armed for room attachment")
	}
	if err = response.ManagedContext.Validate(SubjectNamespace, client.sessionID); err != nil {
		return connectorchat.ManagedContext{}, err
	}
	return *response.ManagedContext, nil
}

// Status reads the managed controller's current activity through the
// binding-scoped driver: idle or busy while it observes the session, unknown
// before system/init and after the stream ends. The time is the plugin's
// observation of its controller, not a native event time. It also carries
// what the native stream reported, each item with its own observation time.
func (client *DriverClient) Status(ctx context.Context) (managedStatus, error) {
	response, err := client.roundTrip(ctx, map[string]any{"version": driverProtocolVersion, "method": "status", "binding_id": client.bindingID, "native_session_id": client.sessionID, "input_id": "", "command_uuid": "", "text": ""})
	if err != nil {
		return managedStatus{}, err
	}
	if response.Version != driverProtocolVersion || response.NativeSessionID != client.sessionID || response.Outcome != "succeeded" || response.ManagedContext != nil ||
		response.InputID != "" || response.CommandUUID != "" || response.Code != "" || response.Summary != "" || response.ReceiptState != "" ||
		(response.Status != "idle" && response.Status != "busy" && response.Status != "unknown") {
		return managedStatus{}, fmt.Errorf("Claude driver status was refused or malformed (outcome %q, code %q)", response.Outcome, response.Code)
	}
	observed, err := time.Parse(time.RFC3339Nano, response.ObservedAt)
	if err != nil {
		return managedStatus{}, errors.New("Claude driver status has no valid observation time")
	}
	runtime, dropped := decodeDriverRuntime(response.Runtime)
	return managedStatus{Activity: localroom.AgentStatus{Status: response.Status, ObservedAt: &observed}, Runtime: runtime, Dropped: dropped}, nil
}

func driverCommandUUID(sessionID, inputID string) (string, error) {
	canonical, err := canonicalSubject(sessionID)
	if err != nil || canonical != sessionID || !validDriverInputID(inputID) {
		return "", errors.New("canonical Claude session and Teamup delivery are required")
	}
	return uuid.NewSHA1(driverCommandNS, []byte(sessionID+"\x00"+inputID)).String(), nil
}

func validateDriverResponse(response DriverResponse, inputID, command, sessionID string) error {
	if response.ManagedContext != nil || response.Status != "" || response.ObservedAt != "" || len(response.Runtime) != 0 {
		return errors.New("unexpected private managed context, status or runtime")
	}
	if response.Version != driverProtocolVersion || response.InputID != inputID || response.CommandUUID != command || response.NativeSessionID != sessionID {
		return errors.New("driver response identity mismatch")
	}
	switch response.Outcome {
	case "succeeded":
		if response.ReceiptState != "queued" || response.Code != "" || response.Summary != "" {
			return errors.New("invalid successful driver response")
		}
	case "failed", "outcome_unknown":
		if response.Code == "" || response.Summary == "" || response.ReceiptState != "" {
			return errors.New("invalid terminal driver response")
		}
	default:
		return errors.New("invalid driver outcome")
	}
	return nil
}

func readDriverFrame(reader *bufio.Reader, target any) error {
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) == 0 || len(line) > driverMaximumFrame {
		return errors.New("read bounded driver response")
	}
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(target); err != nil {
		return errors.New("decode driver response")
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("decode trailing driver data")
	}
	return nil
}

func validateDriverSocket(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("driver socket path is not canonical")
	}
	directory := filepath.Dir(path)
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("driver directory is not private")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("driver directory has the wrong owner")
	}
	socket, err := os.Lstat(path)
	if err != nil || socket.Mode()&os.ModeSocket == 0 || socket.Mode()&os.ModeSymlink != 0 || socket.Mode().Perm()&0o077 != 0 {
		return errors.New("driver endpoint is not a private Unix socket")
	}
	return nil
}

func validDriverInputID(value string) bool {
	if !driverInputPattern.MatchString(value) {
		return false
	}
	return strings.ContainsRune("048cgmrw", rune(value[len(value)-1]))
}

func effectError(operation string, mayHaveEffect bool, cause error) error {
	return &DriverError{Operation: operation, DefiniteNoEffect: !mayHaveEffect, OutcomeUnknown: mayHaveEffect, Cause: cause}
}

// managedStatus is one managed status read: the controller's activity and
// what its native stream reported.
type managedStatus struct {
	Activity localroom.AgentStatus
	Runtime  connectorchat.RuntimePatch
	// Dropped names runtime that failed its own decode or validation; the
	// activity and every other item are still published.
	Dropped error
}

// driverRuntimeItems are the only items the managed stream reports.
var driverRuntimeItems = map[string]bool{"harness": true, "model": true, "context": true, "session_cost": true}

// decodeDriverRuntime decodes the status response's runtime apart from the
// response itself, so a bad runtime never fails the status read: a
// non-object or an unknown key drops the whole runtime, and each known item
// is decoded and validated on its own, so one bad item is dropped while its
// siblings stand.
func decodeDriverRuntime(raw json.RawMessage) (connectorchat.RuntimePatch, error) {
	var patch connectorchat.RuntimePatch
	if len(raw) == 0 {
		return patch, nil
	}
	var items map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return patch, errors.New("managed Claude runtime is not an object; dropped")
	}
	for key := range items {
		if !driverRuntimeItems[key] {
			return connectorchat.RuntimePatch{}, fmt.Errorf("managed Claude runtime has an unknown item %q; dropped", key)
		}
	}
	var problems []error
	// required names each item's non-nullable fields: the strict decode
	// would read a null or missing one as its zero value, so each must be
	// present and not null.
	item := func(name string, required []string, target any, keep func() connectorchat.RuntimePatch, set func()) {
		value, present := items[name]
		if !present {
			return
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(value, &fields); err != nil {
			problems = append(problems, fmt.Errorf("managed Claude runtime %s: %w", name, err))
			return
		}
		for _, field := range required {
			if raw, ok := fields[field]; !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				problems = append(problems, fmt.Errorf("managed Claude runtime %s: %s is null or missing", name, field))
				return
			}
		}
		decoder := json.NewDecoder(bytes.NewReader(value))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(target); err != nil {
			problems = append(problems, fmt.Errorf("managed Claude runtime %s: %w", name, err))
			return
		}
		if err := keep().Validate(); err != nil {
			problems = append(problems, fmt.Errorf("managed Claude runtime %s: %w", name, err))
			return
		}
		set()
	}
	var harness connectorchat.RuntimeHarness
	item("harness", []string{"id", "observed_at", "source"}, &harness, func() connectorchat.RuntimePatch { return connectorchat.RuntimePatch{Harness: &harness} }, func() { patch.Harness = &harness })
	var model connectorchat.RuntimeModel
	item("model", []string{"id", "observed_at", "source"}, &model, func() connectorchat.RuntimePatch { return connectorchat.RuntimePatch{Model: &model} }, func() { patch.Model = &model })
	var used connectorchat.RuntimeContext
	item("context", []string{"used_tokens", "observed_at", "source"}, &used, func() connectorchat.RuntimePatch { return connectorchat.RuntimePatch{Context: &used} }, func() { patch.Context = &used })
	var cost connectorchat.RuntimeSessionCost
	item("session_cost", []string{"usd", "observed_at", "source"}, &cost, func() connectorchat.RuntimePatch { return connectorchat.RuntimePatch{SessionCost: &cost} }, func() { patch.SessionCost = &cost })
	return patch, errors.Join(problems...)
}
