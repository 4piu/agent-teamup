// Package codex controls the pinned Codex App Server process. It is an adapter
// boundary and deliberately imports no Teamup implementation package.
package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const PinnedVersion = "0.153.4"

const (
	AdapterID        = "codex-app-server"
	SubjectNamespace = "codex"
)

// ValidThreadID reports whether value is the canonical native thread identity
// accepted by the pinned App Server contract. It lets manager-side observers
// validate notification routing without duplicating the identity grammar.
func ValidThreadID(value string) bool { return canonicalID.MatchString(value) }

type ErrorKind string

const (
	ErrorRPC                    ErrorKind = "rpc"
	ErrorBusy                   ErrorKind = "busy"
	ErrorMissingTeamupTransport ErrorKind = "missing_teamup_transport"
	ErrorTransport              ErrorKind = "transport"
	ErrorProtocol               ErrorKind = "protocol"
	ErrorTimeout                ErrorKind = "timeout"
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
	ID              string          `json:"id"`
	SessionID       string          `json:"sessionId"`
	CLIVersion      string          `json:"cliVersion"`
	CWD             string          `json:"cwd"`
	Model           *string         `json:"model"`
	ReasoningEffort *string         `json:"reasoningEffort"`
	DaybreakEnabled *bool           `json:"daybreakEnabled"`
	Source          string          `json:"source"`
	ParentThreadID  *string         `json:"parentThreadId"`
	Status          ThreadStatus    `json:"status"`
	Turns           []Turn          `json:"turns"`
	Raw             json.RawMessage `json:"-"`
}

type ThreadStatus struct {
	Type string `json:"type"`
}

type Turn struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Items  json.RawMessage `json:"items"`
	// Error is the harness-reported failure of a failed turn, as sent.
	Error json.RawMessage `json:"error,omitempty"`
}

// FailureInfo returns the message and the error kind of a failed turn. The
// kind is Codex's codexErrorInfo: a plain name, or the name of the single
// key of an object. Both are empty when the turn carries no error.
func (turn Turn) FailureInfo() (message, kind string) {
	if len(turn.Error) == 0 || string(turn.Error) == "null" {
		return "", ""
	}
	var value struct {
		Message        string          `json:"message"`
		CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
	}
	if json.Unmarshal(turn.Error, &value) != nil {
		return "", ""
	}
	var name string
	if json.Unmarshal(value.CodexErrorInfo, &name) == nil {
		return value.Message, name
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(value.CodexErrorInfo, &object) == nil && len(object) == 1 {
		for key := range object {
			return value.Message, key
		}
	}
	return value.Message, ""
}

func (turn Turn) Terminal() bool {
	return turn.Status == "completed" || turn.Status == "failed" || turn.Status == "interrupted"
}

type Notification struct {
	ObservedAt time.Time
	Sequence   uint64
	Method     string
	Params     json.RawMessage
	// Raw is the whole message as the app server sent it, envelope included.
	Raw json.RawMessage
}

// ModelOption is one bounded, validated choice from the live Codex account's
// complete model catalog. It contains request values, never provider account
// identifiers.
type ModelOption struct {
	Model                  string
	DisplayName            string
	Hidden                 bool
	DefaultReasoningEffort string
	ReasoningEfforts       []string
}

// SettingsObservation is the exact, independently confirmed future-turn
// setting pair for one loaded native thread.
type SettingsObservation struct {
	ThreadID        string
	Model           string
	ReasoningEffort string
}

type StartOptions struct {
	CWD              string
	Model            string
	ReasoningEffort  string
	Sandbox          string
	Config           map[string]any
	BaseInstructions string
	Ephemeral        bool
}

type ResumeOptions struct {
	ThreadID        string
	CWD             string
	Model           string
	ReasoningEffort string
	Sandbox         string
	Config          map[string]any
}

type SandboxObservation struct {
	Type string          `json:"type"`
	Raw  json.RawMessage `json:"-"`
}

type ControllerObservation struct {
	Thread          Thread
	CWD             string
	Model           string
	ReasoningEffort *string
	Sandbox         string
	SandboxPolicy   SandboxObservation
	ApprovalPolicy  string
}
