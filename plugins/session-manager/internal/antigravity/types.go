package antigravity

import (
	"errors"
	"fmt"
	"time"
)

type ErrorKind string

const (
	ErrorTransport ErrorKind = "transport"
	ErrorProtocol  ErrorKind = "protocol"
	ErrorTimeout   ErrorKind = "timeout"
)

// ControllerError preserves Teamup's retry boundary. Once a complete prompt
// write is attempted, loss of the corresponding result is outcome-unknown.
type ControllerError struct {
	Kind             ErrorKind
	Operation        string
	Message          string
	DefiniteNoEffect bool
	OutcomeUnknown   bool
	Cause            error
}

func (err *ControllerError) Error() string {
	return fmt.Sprintf("antigravity %s: %s", err.Operation, err.Message)
}

func (err *ControllerError) Unwrap() error { return err.Cause }

func AsControllerError(err error) (*ControllerError, bool) {
	var target *ControllerError
	return target, errors.As(err, &target)
}

type LaunchOptions struct {
	Executable             string
	Args                   []string
	Directory              string
	Environment            []string
	ExpectedConversationID string
	CloseGrace             time.Duration
}

type Initialization struct {
	ConversationID string
	Directory      string
	Tools          []string
	PermissionMode string
	Model          string
	Agent          string
}

type Result struct {
	ConversationID string
	Status         string
	Response       string
	Error          string
	NumTurns       int
}
