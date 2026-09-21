// Package codex controls the pinned Codex App Server process. It is an adapter
// boundary and deliberately imports no Teamup implementation package.
package codex

import (
	"encoding/json"
	"errors"
	"fmt"
)

const PinnedVersion = "0.153.4"

type ErrorKind string

const (
	ErrorRPC       ErrorKind = "rpc"
	ErrorBusy      ErrorKind = "busy"
	ErrorTransport ErrorKind = "transport"
	ErrorProtocol  ErrorKind = "protocol"
	ErrorTimeout   ErrorKind = "timeout"
)

type ControllerError struct {
	Kind             ErrorKind
	Method           string
	Code             int
	Message          string
	DefiniteNoEffect bool
	OutcomeUnknown   bool
	Cause            error
}

func (e *ControllerError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("codex %s: %s (%d)", e.Method, e.Message, e.Code)
	}
	return fmt.Sprintf("codex %s: %s", e.Method, e.Message)
}
func (e *ControllerError) Unwrap() error { return e.Cause }

func AsControllerError(err error) (*ControllerError, bool) {
	var target *ControllerError
	return target, errors.As(err, &target)
}

type Thread struct {
	ID     string          `json:"id"`
	CWD    string          `json:"cwd"`
	Status ThreadStatus    `json:"status"`
	Turns  []Turn          `json:"turns"`
	Raw    json.RawMessage `json:"-"`
}

type ThreadStatus struct {
	Type string `json:"type"`
}

type Turn struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Items  json.RawMessage `json:"items"`
}

func (turn Turn) Terminal() bool {
	return turn.Status == "completed" || turn.Status == "failed" || turn.Status == "interrupted"
}

type Notification struct {
	Method string
	Params json.RawMessage
}

type StartOptions struct {
	CWD              string
	Model            string
	Config           map[string]any
	BaseInstructions string
}

type ResumeOptions struct {
	ThreadID string
	CWD      string
	Model    string
	Config   map[string]any
}
