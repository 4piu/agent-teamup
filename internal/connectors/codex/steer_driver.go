package codex

import (
	"bufio"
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
)

const (
	steerDriverProtocolVersion = 1
	steerDriverMaximumFrame    = 24 << 10
	steerDriverMaximumText     = 16 << 10
	steerDriverTimeout         = 30 * time.Second
)

var (
	steerDriverBindingPattern  = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)
	steerDriverDeliveryPattern = regexp.MustCompile(`^del_[0-9abcdefghjkmnpqrstvwxyz]{26}$`)
)

type SteerDriverResponse struct {
	Version        int    `json:"version"`
	DeliveryID     string `json:"delivery_id,omitempty"`
	NativeThreadID string `json:"native_thread_id,omitempty"`
	ActiveTurnID   string `json:"active_turn_id,omitempty"`
	Outcome        string `json:"outcome"`
	Code           string `json:"code,omitempty"`
	Summary        string `json:"summary,omitempty"`
	ReceiptState   string `json:"receipt_state,omitempty"`
}

type SteerDriverError struct {
	Operation        string
	DefiniteNoEffect bool
	OutcomeUnknown   bool
	Cause            error
}

func (err *SteerDriverError) Error() string {
	return fmt.Sprintf("Codex steer driver %s failed", err.Operation)
}
func (err *SteerDriverError) Unwrap() error { return err.Cause }

type SteerDriver interface {
	Execute(context.Context, string, string) (SteerDriverResponse, error)
}

// SteerDriverClient invokes one manager-owned App Server through a private
// binding-scoped socket. It sends exactly one immutable delivery request and
// never retries after the request write begins.
type SteerDriverClient struct {
	socketPath string
	bindingID  string
	threadID   string
}

func NewSteerDriverClient(socketPath, bindingID, threadID string) (*SteerDriverClient, error) {
	if !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath ||
		!steerDriverBindingPattern.MatchString(bindingID) {
		return nil, errors.New("canonical steer driver socket and binding are required")
	}
	canonical, err := canonicalThreadID(threadID)
	if err != nil || canonical != threadID {
		return nil, errors.New("canonical Codex thread is required")
	}
	return &SteerDriverClient{socketPath: socketPath, bindingID: bindingID, threadID: threadID}, nil
}

func (client *SteerDriverClient) Execute(ctx context.Context, deliveryID, text string) (SteerDriverResponse, error) {
	if !validSteerDeliveryID(deliveryID) || len(text) == 0 || len(text) > steerDriverMaximumText || strings.IndexByte(text, 0) >= 0 {
		return SteerDriverResponse{}, &SteerDriverError{Operation: "validate", DefiniteNoEffect: true, Cause: errors.New("invalid immutable steer delivery input")}
	}
	if err := validateSteerDriverSocket(client.socketPath); err != nil {
		return SteerDriverResponse{}, &SteerDriverError{Operation: "connect", DefiniteNoEffect: true, Cause: err}
	}
	request := struct {
		Version        int    `json:"version"`
		BindingID      string `json:"binding_id"`
		NativeThreadID string `json:"native_thread_id"`
		DeliveryID     string `json:"delivery_id"`
		Text           string `json:"text"`
	}{steerDriverProtocolVersion, client.bindingID, client.threadID, deliveryID, text}
	encoded, err := json.Marshal(request)
	if err != nil || len(encoded)+1 > steerDriverMaximumFrame {
		return SteerDriverResponse{}, &SteerDriverError{Operation: "encode", DefiniteNoEffect: true, Cause: errors.New("invalid bounded steer driver request")}
	}
	encoded = append(encoded, '\n')

	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", client.socketPath)
	if err != nil {
		return SteerDriverResponse{}, &SteerDriverError{Operation: "connect", DefiniteNoEffect: true, Cause: err}
	}
	defer connection.Close()
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		return SteerDriverResponse{}, &SteerDriverError{Operation: "connect", DefiniteNoEffect: true, Cause: errors.New("steer driver connection is not Unix")}
	}
	if err = validateSteerDriverPeer(unixConnection); err != nil {
		return SteerDriverResponse{}, &SteerDriverError{Operation: "authenticate", DefiniteNoEffect: true, Cause: err}
	}
	deadline := time.Now().Add(steerDriverTimeout)
	if value, present := ctx.Deadline(); present && value.Before(deadline) {
		deadline = value
	}
	if err = unixConnection.SetDeadline(deadline); err != nil {
		return SteerDriverResponse{}, &SteerDriverError{Operation: "deadline", DefiniteNoEffect: true, Cause: err}
	}
	written := 0
	for written < len(encoded) {
		count, writeErr := unixConnection.Write(encoded[written:])
		written += count
		if writeErr != nil || count == 0 {
			if writeErr == nil {
				writeErr = io.ErrShortWrite
			}
			return SteerDriverResponse{}, steerDriverEffectError("write", written > 0, writeErr)
		}
	}
	var response SteerDriverResponse
	if err = readSteerDriverFrame(bufio.NewReaderSize(unixConnection, steerDriverMaximumFrame+1), &response); err != nil {
		return SteerDriverResponse{}, steerDriverEffectError("read", true, err)
	}
	if err = validateSteerDriverResponse(response, deliveryID, client.threadID); err != nil {
		return SteerDriverResponse{}, steerDriverEffectError("validate-response", true, err)
	}
	return response, nil
}

func validateSteerDriverResponse(response SteerDriverResponse, deliveryID, threadID string) error {
	if response.Version != steerDriverProtocolVersion || response.DeliveryID != deliveryID || response.NativeThreadID != threadID {
		return errors.New("steer driver response identity mismatch")
	}
	switch response.Outcome {
	case "succeeded":
		if response.ReceiptState != "steered" || response.Code != "" || response.Summary != "" {
			return errors.New("invalid successful steer driver response")
		}
		canonical, err := canonicalThreadID(response.ActiveTurnID)
		if err != nil || canonical != response.ActiveTurnID {
			return errors.New("invalid successful steer driver response")
		}
	case "failed", "outcome_unknown":
		if response.Code == "" || response.Summary == "" || response.ReceiptState != "" || response.ActiveTurnID != "" {
			return errors.New("invalid terminal steer driver response")
		}
	default:
		return errors.New("invalid steer driver outcome")
	}
	return nil
}

func readSteerDriverFrame(reader *bufio.Reader, target any) error {
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) == 0 || len(line) > steerDriverMaximumFrame {
		return errors.New("read bounded steer driver response")
	}
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(target); err != nil {
		return errors.New("decode steer driver response")
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("decode trailing steer driver data")
	}
	return nil
}

func validateSteerDriverSocket(path string) error {
	directory := filepath.Dir(path)
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("steer driver directory is not private")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("steer driver directory has the wrong owner")
	}
	socket, err := os.Lstat(path)
	if err != nil || socket.Mode()&os.ModeSocket == 0 || socket.Mode()&os.ModeSymlink != 0 || socket.Mode().Perm()&0o077 != 0 {
		return errors.New("steer driver endpoint is not a private Unix socket")
	}
	return nil
}

func validateSteerDriverPeer(connection *net.UnixConn) error {
	raw, err := connection.SyscallConn()
	if err != nil {
		return err
	}
	var credentials *syscall.Ucred
	var socketErr error
	if err = raw.Control(func(fd uintptr) {
		credentials, socketErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || socketErr != nil || credentials == nil || credentials.Uid != uint32(os.Getuid()) {
		return errors.New("steer driver peer UID mismatch")
	}
	return nil
}

func validSteerDeliveryID(value string) bool {
	return steerDriverDeliveryPattern.MatchString(value) && strings.ContainsRune("048cgmrw", rune(value[len(value)-1]))
}

func steerDriverEffectError(operation string, mayHaveEffect bool, cause error) error {
	return &SteerDriverError{Operation: operation, DefiniteNoEffect: !mayHaveEffect, OutcomeUnknown: mayHaveEffect, Cause: cause}
}
