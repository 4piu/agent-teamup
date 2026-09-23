// Package geminiacp maps the pinned Gemini CLI ACP surface onto Teamup's
// harness-specific capability contract. This first slice is model-free and
// performs no authentication or session operation.
package geminiacp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
)

const (
	AdapterID        = "gemini-acp"
	PinnedVersion    = "0.60.0"
	SubjectNamespace = "gemini/acp-session-v1"
)

var pinnedAuthMethods = []string{"gateway", "gemini-api-key", "oauth-personal", "vertex-ai"}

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
	Capabilities Capabilities
}

// Probe verifies one exact Gemini CLI executable and performs only ACP
// initialize. It never authenticates, creates, loads, prompts, or mutates a
// native session.
func Probe(ctx context.Context, options ProbeOptions) (Observation, error) {
	if options.Executable == "" {
		return Observation{}, errors.New("Gemini executable is required")
	}
	if !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return Observation{}, errors.New("Gemini probe directory must be canonical and absolute")
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if timeout > 30*time.Second {
		return Observation{}, errors.New("Gemini probe timeout exceeds 30 seconds")
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	version, err := executableVersion(probeCtx, options)
	if err != nil {
		return Observation{}, err
	}
	if version != PinnedVersion {
		return Observation{}, fmt.Errorf("Gemini CLI version must be exactly %s (got %s)", PinnedVersion, version)
	}
	controller, err := copilotacp.Launch(probeCtx, copilotacp.LaunchOptions{
		Executable: options.Executable,
		Args:       append(append([]string(nil), options.ArgumentPrefix...), "--acp"),
		Directory:  options.Directory, Environment: append([]string(nil), options.Environment...),
		CloseGrace: 500 * time.Millisecond,
	})
	if err != nil {
		return Observation{}, fmt.Errorf("start Gemini ACP: %w", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = controller.Close(closeCtx)
	}()
	negotiated, err := controller.Initialize(probeCtx)
	if err != nil {
		return Observation{}, fmt.Errorf("initialize Gemini ACP: %w", err)
	}
	capabilities := mapCapabilities(negotiated)
	if err = validateCapabilities(capabilities); err != nil {
		return Observation{}, err
	}
	return Observation{Version: version, Capabilities: capabilities}, nil
}

func mapCapabilities(value copilotacp.Capabilities) Capabilities {
	return Capabilities{
		ProtocolVersion: value.ProtocolVersion, AgentName: value.AgentName, AgentVersion: value.AgentVersion,
		AuthMethods: append([]string(nil), value.AuthMethods...), LoadSession: value.LoadSession,
		HTTPMCP: value.HTTPMCP, SSEMCP: value.SSEMCP, ImagePrompt: value.ImagePrompt,
		AudioPrompt: value.AudioPrompt, EmbeddedContext: value.EmbeddedContext,
	}
}

func validateCapabilities(capabilities Capabilities) error {
	if capabilities.ProtocolVersion != 1 || capabilities.AgentName != "gemini-cli" || capabilities.AgentVersion != PinnedVersion ||
		!capabilities.LoadSession || !capabilities.HTTPMCP || !capabilities.SSEMCP || !capabilities.ImagePrompt ||
		!capabilities.AudioPrompt || !capabilities.EmbeddedContext {
		return errors.New("Gemini ACP capability mismatch")
	}
	authMethods := append([]string(nil), capabilities.AuthMethods...)
	sort.Strings(authMethods)
	if len(authMethods) != len(pinnedAuthMethods) {
		return errors.New("Gemini ACP authentication methods changed")
	}
	for index := range authMethods {
		if authMethods[index] != pinnedAuthMethods[index] {
			return errors.New("Gemini ACP authentication methods changed")
		}
	}
	return nil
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
		return "", fmt.Errorf("read Gemini CLI version: %w", err)
	}
	if stdout.Len() > 256 || stderr.Len() > 4096 {
		return "", errors.New("Gemini CLI version output exceeds probe bounds")
	}
	version := strings.TrimSpace(stdout.String())
	if version == "" || strings.ContainsAny(version, "\r\n\x00") || strings.TrimSpace(stderr.String()) != "" {
		return "", errors.New("Gemini CLI version output is invalid")
	}
	return version, nil
}
