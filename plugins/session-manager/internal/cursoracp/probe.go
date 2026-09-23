// Package cursoracp maps the pinned Cursor CLI ACP surface onto Teamup's
// harness-specific capability contract. The first slice is deliberately
// model-free: it proves the executable and initialize response before any
// authenticated session operation is allowed.
package cursoracp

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
	AdapterID        = "cursor-acp"
	PinnedVersion    = "2026.09.18-9a7762b"
	SubjectNamespace = "cursor/acp-session-v1"
)

// Capabilities is the exact initialize surface accepted for the pinned Cursor
// candidate. Cursor does not return agentInfo in this build, so executable
// version verification remains a separate mandatory observation.
type Capabilities struct {
	ProtocolVersion int
	LoadSession     bool
	HTTPMCP         bool
	SSEMCP          bool
	ImagePrompt     bool
	ListSessions    bool
	CloseSession    bool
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

// Probe verifies one exact Cursor executable and performs only ACP initialize.
// It never authenticates, creates, loads, lists, prompts, or mutates a session.
func Probe(ctx context.Context, options ProbeOptions) (Observation, error) {
	if options.Executable == "" {
		return Observation{}, errors.New("Cursor executable is required")
	}
	if !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return Observation{}, errors.New("Cursor probe directory must be canonical and absolute")
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if timeout > 30*time.Second {
		return Observation{}, errors.New("Cursor probe timeout exceeds 30 seconds")
	}

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	version, err := executableVersion(probeCtx, options)
	if err != nil {
		return Observation{}, err
	}
	if version != PinnedVersion {
		return Observation{}, fmt.Errorf("Cursor CLI version must be exactly %s (got %s)", PinnedVersion, version)
	}

	controller, err := copilotacp.Launch(probeCtx, copilotacp.LaunchOptions{
		Executable:  options.Executable,
		Args:        append(append([]string(nil), options.ArgumentPrefix...), "acp"),
		Directory:   options.Directory,
		Environment: append([]string(nil), options.Environment...),
		CloseGrace:  500 * time.Millisecond,
	})
	if err != nil {
		return Observation{}, fmt.Errorf("start Cursor ACP: %w", err)
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = controller.Close(closeCtx)
	}()

	negotiated, err := controller.Initialize(probeCtx)
	if err != nil {
		return Observation{}, fmt.Errorf("initialize Cursor ACP: %w", err)
	}
	capabilities := Capabilities{
		ProtocolVersion: negotiated.ProtocolVersion,
		LoadSession:     negotiated.LoadSession,
		HTTPMCP:         negotiated.HTTPMCP,
		SSEMCP:          negotiated.SSEMCP,
		ListSessions:    negotiated.ListSessions,
		CloseSession:    negotiated.CloseSession,
	}
	// The generic ACP parser did not previously need promptCapabilities. The
	// pinned Cursor gate requires image=true, so it is added to that bounded
	// negotiated shape rather than inferred from documentation.
	capabilities.ImagePrompt = negotiated.ImagePrompt
	if capabilities.ProtocolVersion != 1 || !capabilities.LoadSession || !capabilities.HTTPMCP ||
		!capabilities.SSEMCP || !capabilities.ImagePrompt || !capabilities.ListSessions || capabilities.CloseSession {
		return Observation{}, fmt.Errorf("Cursor ACP capability mismatch: %+v", capabilities)
	}
	if negotiated.AgentName != "" || negotiated.AgentVersion != "" {
		return Observation{}, errors.New("Cursor ACP unexpectedly returned agentInfo; re-conformance is required")
	}
	return Observation{Version: version, Capabilities: capabilities}, nil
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
		return "", fmt.Errorf("read Cursor CLI version: %w", err)
	}
	if stdout.Len() > 256 || stderr.Len() > 4096 {
		return "", errors.New("Cursor CLI version output exceeds probe bounds")
	}
	version := strings.TrimSpace(stdout.String())
	if version == "" || strings.ContainsAny(version, "\r\n\x00") || strings.TrimSpace(stderr.String()) != "" {
		return "", errors.New("Cursor CLI version output is invalid")
	}
	return version, nil
}
