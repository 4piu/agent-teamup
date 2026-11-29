// Package claude controls a pinned Claude Code stream-JSON process. It is an
// adapter boundary and deliberately imports no Teamup implementation package.
package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	AdapterID        = "claude-stream-json"
	SubjectNamespace = "claude"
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
	CloseGrace        time.Duration
	Managed           bool
	Observe           func(kind string, err error)
	// Taken receives the command UUID of a managed prompt Claude started.
	Taken func(commandUUID string)
	// Limited receives a turn that ended at the account's usage limit, in
	// place of the idle or error Observe would get for it (AUTORESUME L-10).
	Limited func(LimitedTurn)
	// Usage receives usage windows from stream frames and model-free get_usage
	// answers. Providing it enables process-lifetime usage polling.
	Usage          func([]UsageWindow)
	UsageFailure   func(error)
	StartupContext func(used, window int64)
	// Frame observes each accepted stream frame synchronously. It must not block.
	Frame func(json.RawMessage)
	// Transcript returns the path of the conversation's transcript file for
	// a session ID, or "" when it is not known.
	Transcript func(sessionID string) string
	// Idle receives a turn that ended free of the limit but whose transcript
	// couldn't be judged, in place of the Observe "idle" it would get; note
	// says why (L-10).
	Idle func(requestID, note string)
	// Failed is the same for a turn that ended in an error result.
	Failed func(err error, requestID, note string)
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

type FailureCode string

const (
	FailureNone                FailureCode = ""
	FailureAuthRequired        FailureCode = "auth_required"
	FailureProviderUnavailable FailureCode = "provider_unavailable"
)

// FailureCode returns only pinned, live-proven classifications. In particular,
// quota and rate-limit failures remain provider_unavailable until their exact
// structured result shape has been observed; text guesses must not change a
// worker's availability state.
func (result Result) FailureCode() FailureCode {
	if !result.IsError {
		return FailureNone
	}
	if result.TerminalReason == "api_error" && result.LifecycleState == "cancelled" && strings.HasPrefix(strings.TrimSpace(result.Text), "Not logged in") {
		return FailureAuthRequired
	}
	return FailureProviderUnavailable
}
