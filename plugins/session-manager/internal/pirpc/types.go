// Package pirpc controls the pinned Pi coding agent RPC mode. It contains no
// Teamup room state and remains a candidate until authenticated live gates and
// a Teamup extension prove the complete managed profile.
package pirpc

import (
	"errors"
	"fmt"
	"time"
)

const (
	AdapterID        = "pi-rpc"
	PinnedVersion    = "0.87.1"
	SubjectNamespace = "pi/session-v1"
)

type ErrorKind string

const (
	ErrorTransport ErrorKind = "transport"
	ErrorProtocol  ErrorKind = "protocol"
	ErrorTimeout   ErrorKind = "timeout"
	ErrorRemote    ErrorKind = "remote"
)

type ControllerError struct {
	Kind             ErrorKind
	Operation        string
	Message          string
	DefiniteNoEffect bool
	OutcomeUnknown   bool
	Cause            error
}

func (failure *ControllerError) Error() string {
	return fmt.Sprintf("Pi RPC %s: %s", failure.Operation, failure.Message)
}

func (failure *ControllerError) Unwrap() error { return failure.Cause }

func AsControllerError(err error) (*ControllerError, bool) {
	var target *ControllerError
	return target, errors.As(err, &target)
}

type ProbeOptions struct {
	Executable     string
	ArgumentPrefix []string
	Directory      string
	Environment    []string
	Timeout        time.Duration
}

type LaunchOptions struct {
	Executable     string
	ArgumentPrefix []string
	Directory      string
	Environment    []string
	SessionID      string
	Existing       bool
	Provider       string
	Model          string
	Thinking       string
	Extensions     []string
	CloseGrace     time.Duration
}

type State struct {
	SessionID    string `json:"sessionId"`
	SessionFile  string `json:"sessionFile"`
	IsStreaming  bool   `json:"isStreaming"`
	Thinking     string `json:"thinkingLevel"`
	SteeringMode string `json:"steeringMode"`
	FollowUpMode string `json:"followUpMode"`
	Model        any    `json:"model"`
}

type Observation struct {
	Version        string
	State          State
	ThinkingLevels []string
}

type Event struct {
	Sequence uint64
	Type     string
	Raw      []byte
}
