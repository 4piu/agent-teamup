// Package acp controls ACP servers for managed harness adapters.
// It deliberately contains no Teamup room or manager state.
package acp

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const (
	AdapterID        = "copilot-acp"
	SubjectNamespace = "copilot"
)

type ErrorKind string

const (
	ErrorTransport ErrorKind = "transport"
	ErrorProtocol  ErrorKind = "protocol"
	ErrorTimeout   ErrorKind = "timeout"
	ErrorRemote    ErrorKind = "remote"
)

// ControllerError records the native-effect boundary of one ACP operation.
// Once a prompt request has been written, loss before its response is
// outcome-unknown and must not be retried automatically.
type ControllerError struct {
	Kind             ErrorKind
	Operation        string
	Message          string
	DefiniteNoEffect bool
	OutcomeUnknown   bool
	Code             int64
	Cause            error
}

func (failure *ControllerError) Error() string {
	return fmt.Sprintf("ACP %s: %s", failure.Operation, failure.Message)
}

func (failure *ControllerError) Unwrap() error { return failure.Cause }

func AsControllerError(err error) (*ControllerError, bool) {
	var target *ControllerError
	ok := errors.As(err, &target)
	return target, ok
}

type LaunchOptions struct {
	// Update observes live session/update notifications and must not block.
	Update                func(json.RawMessage)
	Executable            string
	Args                  []string
	Directory             string
	Environment           []string
	AcceptedNotifications []string
	CloseGrace            time.Duration
	CancellationGrace     time.Duration
	// PermissionAnswer, when set, chooses the answer to each
	// session/request_permission: the optionId to select, or "" to answer
	// cancelled. It must not block. Nil answers every request cancelled.
	PermissionAnswer func(params json.RawMessage) (optionID string)
}

type Capabilities struct {
	ProtocolVersion int
	AgentName       string
	AgentVersion    string
	AuthMethods     []string
	LoadSession     bool
	HTTPMCP         bool
	SSEMCP          bool
	ImagePrompt     bool
	AudioPrompt     bool
	EmbeddedContext bool
	CloseSession    bool
	ListSessions    bool
	ResumeSession   bool
	DeleteSession   bool
	ForkSession     bool
	AdditionalDirs  bool
	Logout          bool
	MetadataVersion string
	Extensions      map[string]bool
}

type HTTPHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type MCPServer struct {
	Type    string       `json:"type"`
	Name    string       `json:"name"`
	URL     string       `json:"url"`
	Headers []HTTPHeader `json:"headers"`
}

// StdioMCPServer is a client-supplied stdio MCP server in session/load. It
// encodes exactly {"name","command","args","env":[{"name","value"}]}, with no
// "type" field.
type StdioMCPServer struct {
	Name    string   `json:"name"`    // 1–128 bytes, unique among the entries
	Command string   `json:"command"` // canonical absolute path
	Args    []string `json:"args"`    // at most 16, none containing NUL, CR or LF
	Env     []EnvVar `json:"env"`     // at most 16; names ^[A-Z_][A-Z0-9_]*$, unique; values without NUL, CR or LF
}

type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type Session struct {
	ID            string
	ConfigOptions []map[string]any
	Modes         map[string]any
	Models        map[string]any
	// Replayed is, for LoadSessionStdio, the number of session/update frames
	// delivered to LaunchOptions.Update before the load's answer: the replayed
	// transcript. Frames after that count are live.
	Replayed int
}

type SessionInfo struct {
	ID        string `json:"sessionId"`
	CWD       string `json:"cwd"`
	Title     string `json:"title,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

type PromptResult struct {
	SessionID          string
	StopReason         string
	CancellationReason string
	// CancelRequested is why the manager asked for this prompt to be
	// cancelled ("explicit" or "deadline"), set whatever stop reason came
	// back: Copilot answers a cancel with end_turn, so the stop reason alone
	// cannot tell a cancelled turn from a finished one.
	CancelRequested string
}

type PromptOptions struct {
	// CaptureReply keeps just the text from this prompt's streamed reply.
	CaptureReply bool
	// Timeout requests cancellation after this task duration; zero has no limit.
	Timeout time.Duration
}

func ValidSessionID(value string) bool { return canonicalSessionID.MatchString(value) }
