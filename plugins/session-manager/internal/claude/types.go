// Package claude controls a pinned Claude Code stream-JSON process. It is an
// adapter boundary and deliberately imports no Teamup implementation package.
package claude

import (
	"errors"
	"fmt"
	"time"
)

const (
	AdapterID        = "claude-stream-json"
	PinnedVersion    = "2.1.278"
	SubjectNamespace = "claude-code/session/v1"
)

type ErrorKind string

const (
	ErrorTransport ErrorKind = "transport"
	ErrorProtocol  ErrorKind = "protocol"
	ErrorTimeout   ErrorKind = "timeout"
)

// ControllerError records whether a native effect can safely be retried. A
// prompt write followed by a lost lifecycle receipt is outcome-unknown: the
// controller must never infer that the prompt was not accepted.
type ControllerError struct {
	Kind             ErrorKind
	Operation        string
	Message          string
	DefiniteNoEffect bool
	OutcomeUnknown   bool
	Cause            error
}

func (e *ControllerError) Error() string {
	return fmt.Sprintf("claude %s: %s", e.Operation, e.Message)
}

func (e *ControllerError) Unwrap() error { return e.Cause }

func AsControllerError(err error) (*ControllerError, bool) {
	var target *ControllerError
	return target, errors.As(err, &target)
}

type LaunchOptions struct {
	Executable        string
	Args              []string
	Directory         string
	Environment       []string
	ExpectedSessionID string
	ExpectedVersion   string
	CloseGrace        time.Duration
}

type Receipt struct {
	MessageID string
	SessionID string
	State     string
}

type Result struct {
	MessageID      string
	SessionID      string
	Subtype        string
	TerminalReason string
	Text           string
	IsError        bool
	LifecycleState string
}
