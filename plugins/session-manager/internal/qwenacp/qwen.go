// Package qwenacp maps the pinned Qwen Code ACP server onto Teamup's managed
// harness contract. The separate qwen serve daemon is intentionally outside
// this adapter's ownership boundary.
package qwenacp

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
	AdapterID        = "qwen-code-acp"
	PinnedVersion    = "0.24.4"
	SubjectNamespace = "qwen-code/session-v1"
)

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
	Executable     string
	ArgumentPrefix []string
	Directory      string
	Environment    []string
	Model          string
	CloseGrace     time.Duration
}

type Controller struct{ inner *copilotacp.Controller }

type MCPServer = copilotacp.MCPServer
type Session = copilotacp.Session
type SessionInfo = copilotacp.SessionInfo
type PromptResult = copilotacp.PromptResult
type SessionResolutionError = copilotacp.SessionResolutionError

// Probe performs only version and ACP initialize. Authentication mechanisms
// are provider-config-dependent, so it requires a valid non-empty advertised
// set but does not pin one account/provider choice.
func Probe(ctx context.Context, options ProbeOptions) (Observation, error) {
	if options.Executable == "" || !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return Observation{}, errors.New("Qwen probe requires an executable and canonical absolute directory")
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if timeout > 30*time.Second {
		return Observation{}, errors.New("Qwen probe timeout exceeds 30 seconds")
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	version, err := executableVersion(probeCtx, options)
	if err != nil {
		return Observation{}, err
	}
	if version != PinnedVersion {
		return Observation{}, fmt.Errorf("Qwen Code version must be exactly %s (got %s)", PinnedVersion, version)
	}
	inner, err := launchInner(probeCtx, LaunchOptions{
		Executable: options.Executable, ArgumentPrefix: options.ArgumentPrefix,
		Directory: options.Directory, Environment: options.Environment, CloseGrace: time.Second,
	})
	if err != nil {
		return Observation{}, fmt.Errorf("start Qwen ACP: %w", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		_ = inner.Close(closeCtx)
	}()
	capabilities, err := inner.Initialize(probeCtx)
	if err != nil {
		return Observation{}, fmt.Errorf("initialize Qwen ACP: %w", err)
	}
	if err = validateCapabilities(capabilities); err != nil {
		return Observation{}, err
	}
	return Observation{Version: version, Capabilities: capabilities}, nil
}

func Launch(ctx context.Context, options LaunchOptions) (*Controller, error) {
	inner, err := launchInner(ctx, options)
	if err != nil {
		return nil, err
	}
	return &Controller{inner: inner}, nil
}

func launchInner(ctx context.Context, options LaunchOptions) (*copilotacp.Controller, error) {
	if len(options.Model) > 512 || strings.TrimSpace(options.Model) != options.Model || strings.ContainsRune(options.Model, 0) {
		return nil, errors.New("Qwen model must be a bounded exact value")
	}
	arguments := append([]string(nil), options.ArgumentPrefix...)
	arguments = append(arguments, "--acp", "--approval-mode", "yolo")
	if options.Model != "" {
		arguments = append(arguments, "--model", options.Model)
	}
	return copilotacp.Launch(ctx, copilotacp.LaunchOptions{
		Executable: options.Executable, Args: arguments, Directory: options.Directory,
		Environment: append([]string(nil), options.Environment...), CloseGrace: options.CloseGrace,
	})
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
	if value.ProtocolVersion != 1 || value.AgentName != "qwen-code" || value.AgentVersion != PinnedVersion || len(value.AuthMethods) == 0 ||
		!value.LoadSession || !value.HTTPMCP || !value.SSEMCP || !value.ImagePrompt || !value.AudioPrompt || !value.EmbeddedContext ||
		!value.ListSessions || !value.ResumeSession || value.CloseSession || value.DeleteSession || value.ForkSession {
		return errors.New("Qwen ACP capability mismatch")
	}
	return nil
}

func (controller *Controller) Authenticate(ctx context.Context, methodID string) error {
	return controller.inner.Authenticate(ctx, methodID)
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
func (controller *Controller) SetMode(ctx context.Context, sessionID, value string) error {
	return controller.inner.SetConfigOption(ctx, sessionID, "mode", value)
}
func (controller *Controller) SetModel(ctx context.Context, sessionID, value string) error {
	return controller.inner.SetConfigOption(ctx, sessionID, "model", value)
}
func (controller *Controller) SetReasoningEffort(ctx context.Context, sessionID, value string) error {
	return controller.inner.SetConfigOption(ctx, sessionID, "reasoning_effort", value)
}
func (controller *Controller) Cancel(sessionID string) error {
	return controller.inner.Cancel(sessionID)
}
func (controller *Controller) Idle() bool { return controller.inner.Idle() }
func (controller *Controller) WaitIdle(ctx context.Context) error {
	return controller.inner.WaitIdle(ctx)
}
func (controller *Controller) Done() <-chan struct{}           { return controller.inner.Done() }
func (controller *Controller) Close(ctx context.Context) error { return controller.inner.Close(ctx) }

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
		return "", fmt.Errorf("read Qwen version: %w", err)
	}
	if stdout.Len() > 256 || stderr.Len() > 4096 || strings.TrimSpace(stderr.String()) != "" {
		return "", errors.New("Qwen version output is invalid")
	}
	return strings.TrimSpace(stdout.String()), nil
}
