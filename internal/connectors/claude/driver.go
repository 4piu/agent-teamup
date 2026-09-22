package claude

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

	"github.com/google/uuid"
)

const (
	driverProtocolVersion = 1
	driverMaximumFrame    = 24 << 10
	driverMaximumText     = 16 << 10
	driverTimeout         = 30 * time.Second
	commandDomain         = "https://agent-teamup.local/claude-delivery-command/v1"
)

var (
	driverBindingPattern  = regexp.MustCompile(`^bnd_[0-9a-f]{32}$`)
	driverDeliveryPattern = regexp.MustCompile(`^del_[0-9abcdefghjkmnpqrstvwxyz]{26}$`)
	driverCommandNS       = uuid.NewSHA1(uuid.NameSpaceURL, []byte(commandDomain))
)

type DriverResponse struct {
	Version         int    `json:"version"`
	DeliveryID      string `json:"delivery_id,omitempty"`
	CommandUUID     string `json:"command_uuid,omitempty"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	Outcome         string `json:"outcome"`
	Code            string `json:"code,omitempty"`
	Summary         string `json:"summary,omitempty"`
	ReceiptState    string `json:"receipt_state,omitempty"`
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
// caller may replay only the same immutable delivery request.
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

func (client *DriverClient) Execute(ctx context.Context, deliveryID, text string) (DriverResponse, error) {
	command, err := driverCommandUUID(client.sessionID, deliveryID)
	if err != nil || len(text) == 0 || len(text) > driverMaximumText {
		return DriverResponse{}, &DriverError{Operation: "validate", DefiniteNoEffect: true, Cause: errors.New("invalid immutable delivery input")}
	}
	if err = validateDriverSocket(client.socketPath); err != nil {
		return DriverResponse{}, &DriverError{Operation: "connect", DefiniteNoEffect: true, Cause: err}
	}
	request := struct {
		Version         int    `json:"version"`
		BindingID       string `json:"binding_id"`
		NativeSessionID string `json:"native_session_id"`
		DeliveryID      string `json:"delivery_id"`
		CommandUUID     string `json:"command_uuid"`
		Text            string `json:"text"`
	}{driverProtocolVersion, client.bindingID, client.sessionID, deliveryID, command, text}
	encoded, err := json.Marshal(request)
	if err != nil || len(encoded)+1 > driverMaximumFrame {
		return DriverResponse{}, &DriverError{Operation: "encode", DefiniteNoEffect: true, Cause: errors.New("invalid bounded driver request")}
	}
	encoded = append(encoded, '\n')

	dialer := net.Dialer{}
	connection, err := dialer.DialContext(ctx, "unix", client.socketPath)
	if err != nil {
		return DriverResponse{}, &DriverError{Operation: "connect", DefiniteNoEffect: true, Cause: err}
	}
	defer connection.Close()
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
	if err = validateDriverResponse(response, deliveryID, command, client.sessionID); err != nil {
		return DriverResponse{}, effectError("validate-response", true, err)
	}
	return response, nil
}

func driverCommandUUID(sessionID, deliveryID string) (string, error) {
	canonical, err := canonicalSubject(sessionID)
	if err != nil || canonical != sessionID || !validDriverDeliveryID(deliveryID) {
		return "", errors.New("canonical Claude session and Teamup delivery are required")
	}
	return uuid.NewSHA1(driverCommandNS, []byte(sessionID+"\x00"+deliveryID)).String(), nil
}

func validateDriverResponse(response DriverResponse, deliveryID, command, sessionID string) error {
	if response.Version != driverProtocolVersion || response.DeliveryID != deliveryID || response.CommandUUID != command || response.NativeSessionID != sessionID {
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

func validDriverDeliveryID(value string) bool {
	if !driverDeliveryPattern.MatchString(value) {
		return false
	}
	return strings.ContainsRune("048cgmrw", rune(value[len(value)-1]))
}

func effectError(operation string, mayHaveEffect bool, cause error) error {
	return &DriverError{Operation: operation, DefiniteNoEffect: !mayHaveEffect, OutcomeUnknown: mayHaveEffect, Cause: cause}
}
