package cursoracp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
)

const cursorAuthMethod = "cursor_login"

var cursorNotifications = []string{
	"cursor/generate_image",
	"cursor/task",
	"cursor/update_todos",
}

var nativeConversationReferencePattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type LaunchOptions struct {
	Executable     string
	ArgumentPrefix []string
	Directory      string
	Environment    []string
	CloseGrace     time.Duration
}

type HTTPHeader = copilotacp.HTTPHeader
type MCPServer = copilotacp.MCPServer
type PromptResult = copilotacp.PromptResult
type ControllerError = copilotacp.ControllerError

type Session struct {
	ID            string
	ConfigOptions []map[string]any
	Modes         map[string]any
	Models        map[string]any
}

type SessionInfo struct {
	ID        string
	CWD       string
	Title     string
	UpdatedAt string
}

type SessionResolutionError struct{ Code string }

func (failure *SessionResolutionError) Error() string {
	switch failure.Code {
	case "not_found":
		return "Cursor native conversation reference was not found"
	case "ambiguous":
		return "Cursor native conversation reference was not unique"
	default:
		return "Cursor native conversation reference could not be resolved"
	}
}

type Controller struct {
	inner        *copilotacp.Controller
	version      string
	capabilities Capabilities
}

// Launch verifies the exact Cursor executable before opening its ACP process.
// Authentication and session effects remain explicit subsequent operations.
func Launch(ctx context.Context, options LaunchOptions) (*Controller, error) {
	probeOptions := ProbeOptions{
		Executable: options.Executable, ArgumentPrefix: options.ArgumentPrefix,
		Directory: options.Directory, Environment: options.Environment, Timeout: 10 * time.Second,
	}
	version, err := executableVersion(ctx, probeOptions)
	if err != nil {
		return nil, err
	}
	if version != PinnedVersion {
		return nil, errors.New("Cursor CLI version is not pinned")
	}
	inner, err := copilotacp.Launch(ctx, copilotacp.LaunchOptions{
		Executable: options.Executable,
		Args:       append(append([]string(nil), options.ArgumentPrefix...), "acp"),
		Directory:  options.Directory, Environment: append([]string(nil), options.Environment...),
		AcceptedNotifications: append([]string(nil), cursorNotifications...), CloseGrace: options.CloseGrace,
	})
	if err != nil {
		return nil, err
	}
	return &Controller{inner: inner, version: version}, nil
}

func (controller *Controller) Initialize(ctx context.Context) (Capabilities, error) {
	negotiated, err := controller.inner.Initialize(ctx)
	if err != nil {
		return Capabilities{}, err
	}
	capabilities := mapCapabilities(negotiated)
	if err = validateCapabilities(negotiated, capabilities); err != nil {
		return Capabilities{}, err
	}
	controller.capabilities = capabilities
	return capabilities, nil
}

func mapCapabilities(value copilotacp.Capabilities) Capabilities {
	return Capabilities{
		ProtocolVersion: value.ProtocolVersion, LoadSession: value.LoadSession,
		HTTPMCP: value.HTTPMCP, SSEMCP: value.SSEMCP, ImagePrompt: value.ImagePrompt,
		ListSessions: value.ListSessions, CloseSession: value.CloseSession,
	}
}

func validateCapabilities(raw copilotacp.Capabilities, capabilities Capabilities) error {
	if capabilities.ProtocolVersion != 1 || !capabilities.LoadSession || !capabilities.HTTPMCP ||
		!capabilities.SSEMCP || !capabilities.ImagePrompt || !capabilities.ListSessions || capabilities.CloseSession {
		return errors.New("Cursor ACP capability mismatch")
	}
	if raw.AgentName != "" || raw.AgentVersion != "" {
		return errors.New("Cursor ACP unexpectedly returned agentInfo; re-conformance is required")
	}
	return nil
}

func (controller *Controller) Authenticate(ctx context.Context) error {
	return controller.inner.Authenticate(ctx, cursorAuthMethod)
}

func (controller *Controller) NewSession(ctx context.Context, cwd string, servers []MCPServer) (Session, error) {
	session, err := controller.inner.NewSession(ctx, cwd, servers)
	return cursorSession(session), err
}

func (controller *Controller) LoadSession(ctx context.Context, cwd, sessionID string, servers []MCPServer) (Session, error) {
	session, err := controller.inner.LoadSession(ctx, cwd, sessionID, servers)
	return cursorSession(session), err
}

func cursorSession(session copilotacp.Session) Session {
	return Session{ID: session.ID, ConfigOptions: session.ConfigOptions, Modes: session.Modes, Models: session.Models}
}

func (controller *Controller) Prompt(ctx context.Context, sessionID, text string) (PromptResult, error) {
	return controller.inner.Prompt(ctx, sessionID, text)
}

func (controller *Controller) Cancel(sessionID string) error {
	return controller.inner.Cancel(sessionID)
}

func (controller *Controller) SetMode(ctx context.Context, sessionID, modeID string) error {
	switch modeID {
	case "agent", "plan", "ask":
	default:
		return errors.New("Cursor mode must be agent, plan, or ask")
	}
	return controller.inner.SetMode(ctx, sessionID, modeID)
}

func (controller *Controller) SetModel(ctx context.Context, sessionID, modelID string) error {
	return controller.inner.SetModel(ctx, sessionID, modelID)
}

func (controller *Controller) SetConfigOption(ctx context.Context, sessionID, configID, value string) error {
	return controller.inner.SetConfigOption(ctx, sessionID, configID, value)
}

func (controller *Controller) ListSessions(ctx context.Context, cwd string) ([]SessionInfo, error) {
	listed, err := controller.inner.ListSessions(ctx, cwd)
	if err != nil {
		return nil, err
	}
	result := make([]SessionInfo, len(listed))
	for index, session := range listed {
		result[index] = SessionInfo{ID: session.ID, CWD: session.CWD, Title: session.Title, UpdatedAt: session.UpdatedAt}
	}
	return result, nil
}

func NativeConversationReference(sessionID string) (string, error) {
	if !copilotacp.ValidSessionID(sessionID) {
		return "", errors.New("invalid exact Cursor conversation identity")
	}
	sum := sha256.Sum256([]byte(AdapterID + "\x00" + SubjectNamespace + "\x00" + sessionID))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func (controller *Controller) ResolveSessionReference(ctx context.Context, cwd, reference string) (SessionInfo, error) {
	if !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd || !nativeConversationReferencePattern.MatchString(reference) {
		return SessionInfo{}, errors.New("invalid Cursor session reference query")
	}
	sessions, err := controller.ListSessions(ctx, cwd)
	if err != nil {
		return SessionInfo{}, err
	}
	sort.Slice(sessions, func(left, right int) bool { return sessions[left].ID < sessions[right].ID })
	var match SessionInfo
	matches := 0
	for _, session := range sessions {
		candidate, referenceErr := NativeConversationReference(session.ID)
		if referenceErr != nil {
			return SessionInfo{}, &SessionResolutionError{Code: "invalid_catalog"}
		}
		if candidate == reference {
			match, matches = session, matches+1
		}
	}
	switch matches {
	case 0:
		return SessionInfo{}, &SessionResolutionError{Code: "not_found"}
	case 1:
		return match, nil
	default:
		return SessionInfo{}, &SessionResolutionError{Code: "ambiguous"}
	}
}

func (controller *Controller) Version() string { return controller.version }
func (controller *Controller) Idle() bool      { return controller.inner.Idle() }
func (controller *Controller) WaitIdle(ctx context.Context) error {
	return controller.inner.WaitIdle(ctx)
}
func (controller *Controller) Updates() []json.RawMessage      { return controller.inner.Updates() }
func (controller *Controller) Done() <-chan struct{}           { return controller.inner.Done() }
func (controller *Controller) Close(ctx context.Context) error { return controller.inner.Close(ctx) }
func (controller *Controller) Stderr() string                  { return controller.inner.Stderr() }

func AsControllerError(err error) (*ControllerError, bool) {
	return copilotacp.AsControllerError(err)
}

func AsSessionResolutionError(err error) (*SessionResolutionError, bool) {
	var target *SessionResolutionError
	return target, errors.As(err, &target)
}
