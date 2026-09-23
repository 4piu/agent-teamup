// Package antigravity owns exact-version, model-free conformance for the
// Antigravity CLI persistent structured-process candidate.
package antigravity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	AdapterID        = "antigravity-stream-json"
	PinnedVersion    = "1.2.9"
	SubjectNamespace = "antigravity/conversation-v1"
)

var requiredHelpFlags = []string{
	"--input-format", "--output-format", "--conversation", "--continue",
	"--model", "--effort", "--dangerously-skip-permissions", "--remote-control",
}

type ProbeOptions struct {
	Executable     string
	ArgumentPrefix []string
	Directory      string
	Environment    []string
	Timeout        time.Duration
}

type Observation struct {
	Version string
	Flags   []string
}

// Probe verifies only the exact executable and its documented local command
// surface. It deliberately avoids print mode because an empty profile begins
// interactive OAuth even for nominally read-only slash commands.
func Probe(ctx context.Context, options ProbeOptions) (Observation, error) {
	if options.Executable == "" {
		return Observation{}, errors.New("Antigravity executable is required")
	}
	if !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return Observation{}, errors.New("Antigravity probe directory must be canonical and absolute")
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if timeout > 30*time.Second {
		return Observation{}, errors.New("Antigravity probe timeout exceeds 30 seconds")
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	versionOutput, err := runBounded(probeCtx, options, 1024, "--version")
	if err != nil {
		return Observation{}, fmt.Errorf("read Antigravity version: %w", err)
	}
	version := strings.TrimSpace(versionOutput)
	if version != PinnedVersion {
		return Observation{}, fmt.Errorf("Antigravity CLI version must be exactly %s (got %s)", PinnedVersion, version)
	}
	help, err := runBounded(probeCtx, options, 128<<10, "--help")
	if err != nil {
		return Observation{}, fmt.Errorf("read Antigravity help: %w", err)
	}
	for _, flag := range requiredHelpFlags {
		if !strings.Contains(help, flag) {
			return Observation{}, fmt.Errorf("Antigravity CLI is missing required flag %s", flag)
		}
	}
	return Observation{Version: version, Flags: append([]string(nil), requiredHelpFlags...)}, nil
}

func runBounded(ctx context.Context, options ProbeOptions, maximum int, arguments ...string) (string, error) {
	commandArguments := append(append([]string(nil), options.ArgumentPrefix...), arguments...)
	command := exec.CommandContext(ctx, options.Executable, commandArguments...)
	command.Dir = options.Directory
	if options.Environment != nil {
		command.Env = append([]string(nil), options.Environment...)
	}
	var output boundedBuffer
	output.maximum = maximum
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		if output.exceeded {
			return "", errors.New("command output exceeds probe bound")
		}
		return "", err
	}
	if output.exceeded {
		return "", errors.New("command output exceeds probe bound")
	}
	return output.buffer.String(), nil
}

type boundedBuffer struct {
	buffer   bytes.Buffer
	maximum  int
	exceeded bool
}

func (buffer *boundedBuffer) Write(value []byte) (int, error) {
	if buffer.exceeded {
		return len(value), nil
	}
	remaining := buffer.maximum - buffer.buffer.Len()
	if remaining <= 0 {
		buffer.exceeded = true
		return len(value), nil
	}
	write := value
	if len(write) > remaining {
		write = write[:remaining]
		buffer.exceeded = true
	}
	_, _ = buffer.buffer.Write(write)
	return len(value), nil
}
