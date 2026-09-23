// Package grokacp maps the pinned Grok Build ACP server onto Teamup's managed
// harness contract. It remains candidate-only until an authenticated lifecycle
// gate proves MCP attachment and exact resume.
package grokacp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
)

const (
	AdapterID        = "grok-build-acp"
	PinnedVersion    = "1.0.41"
	PinnedBuild      = "4220f3b224a6"
	SubjectNamespace = "grok-build/session-v1"
)

var acceptedNotifications = []string{
	"x.ai/search/fuzzy/status", "x.ai/git/worktree/status", "x.ai/fs_notify",
	"x.ai/fs/index", "x.ai/fs/index/delta", "x.ai/session_notification", "x.ai/session/update",
}

type ProbeOptions struct {
	Executable     string
	ArgumentPrefix []string
	Directory      string
	Environment    []string
	Timeout        time.Duration
}

type Observation struct {
	Version      string
	Capabilities copilotacp.Capabilities
}

type LaunchOptions struct {
	Executable      string
	ArgumentPrefix  []string
	Directory       string
	Environment     []string
	Model           string
	ReasoningEffort string
	CloseGrace      time.Duration
}

type Controller struct{ inner *copilotacp.Controller }

type MCPServer = copilotacp.MCPServer
type Session = copilotacp.Session
type SessionInfo = copilotacp.SessionInfo
type PromptResult = copilotacp.PromptResult
type SessionResolutionError = copilotacp.SessionResolutionError

// Probe performs only version and ACP initialize. It does not authenticate or
// create, load, prompt, or modify a native session.
func Probe(ctx context.Context, options ProbeOptions) (Observation, error) {
	if options.Executable == "" || !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return Observation{}, errors.New("Grok probe requires an executable and canonical absolute directory")
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if timeout > 30*time.Second {
		return Observation{}, errors.New("Grok probe timeout exceeds 30 seconds")
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	version, err := executableVersion(probeCtx, options)
	if err != nil {
		return Observation{}, err
	}
	want := "grok " + PinnedVersion + " (" + PinnedBuild + ")"
	if version != want {
		return Observation{}, fmt.Errorf("Grok CLI version must be exactly %s (got %s)", want, version)
	}
	inner, err := copilotacp.Launch(probeCtx, copilotacp.LaunchOptions{
		Executable: options.Executable, Args: append(append([]string(nil), options.ArgumentPrefix...), "agent", "--no-leader", "stdio"),
		Directory: options.Directory, Environment: append([]string(nil), options.Environment...),
		AcceptedNotifications: acceptedNotifications, CloseGrace: time.Second,
	})
	if err != nil {
		return Observation{}, fmt.Errorf("start Grok ACP: %w", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		_ = inner.Close(closeCtx)
	}()
	capabilities, err := inner.Initialize(probeCtx)
	if err != nil {
		return Observation{}, fmt.Errorf("initialize Grok ACP: %w", err)
	}
	if err = validateCapabilities(capabilities); err != nil {
		return Observation{}, err
	}
	return Observation{Version: version, Capabilities: capabilities}, nil
}

func Launch(ctx context.Context, options LaunchOptions) (*Controller, error) {
	if !validChoice(options.Model) || !validChoice(options.ReasoningEffort) {
		return nil, errors.New("Grok model and effort must be bounded exact values")
	}
	args := append([]string(nil), options.ArgumentPrefix...)
	args = append(args, "agent", "--always-approve", "--no-leader")
	if options.Model != "" {
		args = append(args, "--model", options.Model)
	}
	if options.ReasoningEffort != "" {
		args = append(args, "--reasoning-effort", options.ReasoningEffort)
	}
	args = append(args, "stdio")
	inner, err := copilotacp.Launch(ctx, copilotacp.LaunchOptions{
		Executable: options.Executable, Args: args, Directory: options.Directory,
		Environment:           append([]string(nil), options.Environment...),
		AcceptedNotifications: acceptedNotifications, CloseGrace: options.CloseGrace,
	})
	if err != nil {
		return nil, err
	}
	return &Controller{inner: inner}, nil
}

func (controller *Controller) Initialize(ctx context.Context) (copilotacp.Capabilities, error) {
	capabilities, err := controller.inner.Initialize(ctx)
	if err != nil {
		return copilotacp.Capabilities{}, err
	}
	if err = validateCapabilities(capabilities); err != nil {
		return copilotacp.Capabilities{}, err
	}
	return capabilities, nil
}

func validateCapabilities(value copilotacp.Capabilities) error {
	if value.ProtocolVersion != 1 || value.MetadataVersion != PinnedVersion || value.AgentName != "" || value.AgentVersion != "" ||
		!value.LoadSession || !value.HTTPMCP || !value.SSEMCP || value.ImagePrompt || value.AudioPrompt || !value.EmbeddedContext ||
		!value.CloseSession || !value.ListSessions || !value.ResumeSession || len(value.AuthMethods) != 1 || value.AuthMethods[0] != "grok.com" ||
		!value.Extensions["grokShell"] || !value.Extensions["x.ai/mcp/sdk"] || !value.Extensions["x.ai/pluginDirs"] {
		return errors.New("Grok ACP capability mismatch")
	}
	return nil
}

func (controller *Controller) Authenticate(ctx context.Context) error {
	return controller.inner.Authenticate(ctx, "grok.com")
}

func (controller *Controller) NewSession(ctx context.Context, cwd string, servers []MCPServer) (Session, error) {
	return controller.inner.NewSession(ctx, cwd, servers)
}

func (controller *Controller) LoadSession(ctx context.Context, cwd, sessionID string, servers []MCPServer) (Session, error) {
	return controller.inner.LoadSession(ctx, cwd, sessionID, servers)
}
func (controller *Controller) ResolveSessionReference(ctx context.Context, cwd, reference string) (SessionInfo, error) {
	return controller.inner.ResolveSessionReferenceFor(ctx, cwd, reference, AdapterID, SubjectNamespace)
}
func NativeConversationReference(sessionID string) (string, error) {
	return copilotacp.NativeConversationReferenceFor(AdapterID, SubjectNamespace, sessionID)
}
func AsSessionResolutionError(err error) (*SessionResolutionError, bool) {
	return copilotacp.AsSessionResolutionError(err)
}

func (controller *Controller) Prompt(ctx context.Context, sessionID, text string) (PromptResult, error) {
	return controller.inner.Prompt(ctx, sessionID, text)
}

func (controller *Controller) SetModel(ctx context.Context, sessionID, value string) error {
	return controller.inner.SetConfigOptionChoice(ctx, sessionID, "model", value)
}

func (controller *Controller) SetReasoningEffort(ctx context.Context, sessionID, value string) error {
	return controller.inner.SetConfigOptionChoice(ctx, sessionID, "reasoning_effort", value)
}

func (controller *Controller) Cancel(sessionID string) error {
	return controller.inner.Cancel(sessionID)
}
func (controller *Controller) CloseSession(ctx context.Context, sessionID string) error {
	return controller.inner.CloseSession(ctx, sessionID)
}
func (controller *Controller) Idle() bool { return controller.inner.Idle() }
func (controller *Controller) WaitIdle(ctx context.Context) error {
	return controller.inner.WaitIdle(ctx)
}
func (controller *Controller) Done() <-chan struct{}           { return controller.inner.Done() }
func (controller *Controller) Close(ctx context.Context) error { return controller.inner.Close(ctx) }

func validChoice(value string) bool {
	return len(value) <= 512 && strings.TrimSpace(value) == value && !strings.ContainsRune(value, 0)
}

func executableVersion(ctx context.Context, options ProbeOptions) (string, error) {
	arguments := append(append([]string(nil), options.ArgumentPrefix...), "--version")
	command := exec.CommandContext(ctx, options.Executable, arguments...)
	command.Dir = options.Directory
	if options.Environment != nil {
		command.Env = append([]string(nil), options.Environment...)
	}
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("read Grok version: %w", err)
	}
	if stdout.Len() > 256 || stderr.Len() > 4096 || strings.TrimSpace(stderr.String()) != "" {
		return "", errors.New("Grok version output is invalid")
	}
	return strings.TrimSpace(stdout.String()), nil
}
