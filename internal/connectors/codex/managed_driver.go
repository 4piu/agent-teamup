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
	managedDriverProtocolVersion = 2
	managedDriverMaximumFrame    = 24 << 10
	managedDriverMaximumText     = 16 << 10
	managedDriverTimeout         = 30 * time.Second
)

var (
	managedDriverBindingPattern  = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)
	managedDriverDeliveryPattern = regexp.MustCompile(`^del_[0-9abcdefghjkmnpqrstvwxyz]{26}$`)
)

type ManagedDriverResponse struct {
	Version        int    `json:"version"`
	DeliveryID     string `json:"delivery_id,omitempty"`
	NativeThreadID string `json:"native_thread_id,omitempty"`
	ActiveTurnID   string `json:"active_turn_id,omitempty"`
	Outcome        string `json:"outcome"`
	Code           string `json:"code,omitempty"`
	Summary        string `json:"summary,omitempty"`
	ReceiptState   string `json:"receipt_state,omitempty"`
}

type ManagedDriverError struct {
	Operation        string
	DefiniteNoEffect bool
	OutcomeUnknown   bool
	Cause            error
}

func (err *ManagedDriverError) Error() string {
	return fmt.Sprintf("Codex managed driver %s failed", err.Operation)
}
func (err *ManagedDriverError) Unwrap() error { return err.Cause }

type ManagedDriver interface {
	Execute(context.Context, string, string, string) (ManagedDriverResponse, error)
}

// ManagedDriverClient invokes one manager-owned App Server through a private
// binding-scoped socket. It sends exactly one immutable delivery request and
// never retries after the request write begins.
type ManagedDriverClient struct {
	socketPath string
	bindingID  string
	threadID   string
}

func NewManagedDriverClient(socketPath, bindingID, threadID string) (*ManagedDriverClient, error) {
	if !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath ||
		!managedDriverBindingPattern.MatchString(bindingID) {
		return nil, errors.New("canonical managed driver socket and binding are required")
	}
	canonical, err := canonicalThreadID(threadID)
	if err != nil || canonical != threadID {
		return nil, errors.New("canonical Codex thread is required")
	}
	return &ManagedDriverClient{socketPath: socketPath, bindingID: bindingID, threadID: threadID}, nil
}

func (client *ManagedDriverClient) Execute(ctx context.Context, methodID, deliveryID, text string) (ManagedDriverResponse, error) {
	if (methodID != SteerMethodID && methodID != StartTurnMethodID) || !validManagedDeliveryID(deliveryID) || len(text) == 0 || len(text) > managedDriverMaximumText || strings.IndexByte(text, 0) >= 0 {
		return ManagedDriverResponse{}, &ManagedDriverError{Operation: "validate", DefiniteNoEffect: true, Cause: errors.New("invalid immutable managed delivery input")}
	}
	if err := validateManagedDriverSocket(client.socketPath); err != nil {
		return ManagedDriverResponse{}, &ManagedDriverError{Operation: "connect", DefiniteNoEffect: true, Cause: err}
	}
	request := struct {
		Version        int    `json:"version"`
		MethodID       string `json:"method_id"`
		BindingID      string `json:"binding_id"`
		NativeThreadID string `json:"native_thread_id"`
		DeliveryID     string `json:"delivery_id"`
		Text           string `json:"text"`
	}{managedDriverProtocolVersion, methodID, client.bindingID, client.threadID, deliveryID, text}
	encoded, err := json.Marshal(request)
	if err != nil || len(encoded)+1 > managedDriverMaximumFrame {
		return ManagedDriverResponse{}, &ManagedDriverError{Operation: "encode", DefiniteNoEffect: true, Cause: errors.New("invalid bounded managed driver request")}
	}
	encoded = append(encoded, '\n')

	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", client.socketPath)
	if err != nil {
		return ManagedDriverResponse{}, &ManagedDriverError{Operation: "connect", DefiniteNoEffect: true, Cause: err}
	}
	defer connection.Close()
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		return ManagedDriverResponse{}, &ManagedDriverError{Operation: "connect", DefiniteNoEffect: true, Cause: errors.New("managed driver connection is not Unix")}
	}
	if err = validateManagedDriverPeer(unixConnection); err != nil {
		return ManagedDriverResponse{}, &ManagedDriverError{Operation: "authenticate", DefiniteNoEffect: true, Cause: err}
	}
	deadline := time.Now().Add(managedDriverTimeout)
	if value, present := ctx.Deadline(); present && value.Before(deadline) {
		deadline = value
	}
	if err = unixConnection.SetDeadline(deadline); err != nil {
		return ManagedDriverResponse{}, &ManagedDriverError{Operation: "deadline", DefiniteNoEffect: true, Cause: err}
	}
	written := 0
	for written < len(encoded) {
		count, writeErr := unixConnection.Write(encoded[written:])
		written += count
		if writeErr != nil || count == 0 {
			if writeErr == nil {
				writeErr = io.ErrShortWrite
			}
			return ManagedDriverResponse{}, managedDriverEffectError("write", written > 0, writeErr)
		}
	}
	var response ManagedDriverResponse
	if err = readManagedDriverFrame(bufio.NewReaderSize(unixConnection, managedDriverMaximumFrame+1), &response); err != nil {
		return ManagedDriverResponse{}, managedDriverEffectError("read", true, err)
	}
	if err = validateManagedDriverResponse(response, methodID, deliveryID, client.threadID); err != nil {
		return ManagedDriverResponse{}, managedDriverEffectError("validate-response", true, err)
	}
	return response, nil
}

func validateManagedDriverResponse(response ManagedDriverResponse, methodID, deliveryID, threadID string) error {
	if response.Version != managedDriverProtocolVersion || response.DeliveryID != deliveryID || response.NativeThreadID != threadID {
		return errors.New("managed driver response identity mismatch")
	}
	switch response.Outcome {
	case "succeeded":
		if (methodID == SteerMethodID && response.ReceiptState != "steered") || (methodID == StartTurnMethodID && response.ReceiptState != "turn_started") || response.Code != "" || response.Summary != "" {
			return errors.New("invalid successful managed driver response")
		}
		canonical, err := canonicalThreadID(response.ActiveTurnID)
		if err != nil || canonical != response.ActiveTurnID {
			return errors.New("invalid successful managed driver response")
		}
	case "failed", "outcome_unknown":
		if response.Code == "" || response.Summary == "" || response.ReceiptState != "" || response.ActiveTurnID != "" {
			return errors.New("invalid terminal managed driver response")
		}
	default:
		return errors.New("invalid managed driver outcome")
	}
	return nil
}

func readManagedDriverFrame(reader *bufio.Reader, target any) error {
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) == 0 || len(line) > managedDriverMaximumFrame {
		return errors.New("read bounded managed driver response")
	}
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(target); err != nil {
		return errors.New("decode managed driver response")
	}
	var trailing any
	if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("decode trailing managed driver data")
	}
	return nil
}

func validateManagedDriverSocket(path string) error {
	directory := filepath.Dir(path)
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("managed driver directory is not private")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("managed driver directory has the wrong owner")
	}
	socket, err := os.Lstat(path)
	if err != nil || socket.Mode()&os.ModeSocket == 0 || socket.Mode()&os.ModeSymlink != 0 || socket.Mode().Perm()&0o077 != 0 {
		return errors.New("managed driver endpoint is not a private Unix socket")
	}
	return nil
}

func validateManagedDriverPeer(connection *net.UnixConn) error {
	raw, err := connection.SyscallConn()
	if err != nil {
		return err
	}
	var credentials *syscall.Ucred
	var socketErr error
	if err = raw.Control(func(fd uintptr) {
		credentials, socketErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || socketErr != nil || credentials == nil || credentials.Uid != uint32(os.Getuid()) {
		return errors.New("managed driver peer UID mismatch")
	}
	return nil
}

func validManagedDeliveryID(value string) bool {
	return managedDriverDeliveryPattern.MatchString(value) && strings.ContainsRune("048cgmrw", rune(value[len(value)-1]))
}

func managedDriverEffectError(operation string, mayHaveEffect bool, cause error) error {
	return &ManagedDriverError{Operation: operation, DefiniteNoEffect: !mayHaveEffect, OutcomeUnknown: mayHaveEffect, Cause: cause}
}
