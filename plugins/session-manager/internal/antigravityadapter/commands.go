package antigravityadapter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// Bounds of the CLI reads (host.md §29). The usage read's bound is
// usagepoll.Timeout.
const (
	modelsTimeout = 15 * time.Second
	cleanTimeout  = 15 * time.Second
	maximumModels = 200
	maximumID     = 256
	commandOutput = 1 << 20
)

// CommandResult is one finished `agy` command.
type CommandResult struct {
	Stdout, Stderr string
	ExitCode       int
}

// Runner runs `binary args...` in dir and returns when it exits or ctx ends,
// whose process group it then kills. A non-zero exit is a result, not an error.
type Runner func(ctx context.Context, dir, binary string, args ...string) (CommandResult, error)

// CommandError is a command that exited non-zero. It carries what AG-16 and
// AG-17 read: the exit code and stderr.
type CommandError struct {
	Command  string
	ExitCode int
	Stderr   string
}

func (e *CommandError) Error() string {
	return fmt.Sprintf("agy %s exited %d: %s", e.Command, e.ExitCode, strings.TrimSpace(e.Stderr))
}

func runCommand(ctx context.Context, dir, binary string, args ...string) (CommandResult, error) {
	cmd := nativeprocess.NewCommand(binary, args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	var stdout, stderr limitedBuffer
	stdout.limit, stderr.limit = commandOutput, commandOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return CommandResult{}, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			return CommandResult{}, err
		}
		code := 0
		if exit != nil {
			code = exit.ExitCode()
		}
		return CommandResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: code}, nil
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.PID(), syscall.SIGKILL)
		<-exited
		return CommandResult{}, ctx.Err()
	}
}

type limitedBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - b.buffer.Len(); room > 0 {
		if len(p) < room {
			room = len(p)
		}
		b.buffer.Write(p[:room])
	}
	return len(p), nil
}
func (b *limitedBuffer) String() string { return b.buffer.String() }

func (a *Adapter) binary() string {
	if a.Executable == "" {
		return "agy"
	}
	return a.Executable
}

func (a *Adapter) run(ctx context.Context, timeout time.Duration, args ...string) (CommandResult, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	run := a.Run
	if run == nil {
		run = runCommand
	}
	return run(ctx, a.Project, a.binary(), args...)
}

// readModels is AG-2's `agy models`: the model IDs in the order listed.
func (a *Adapter) readModels(ctx context.Context) ([]string, error) {
	result, err := a.run(ctx, modelsTimeout, "models")
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, &CommandError{Command: "models", ExitCode: result.ExitCode, Stderr: result.Stderr}
	}
	return parseModels(result.Stdout)
}

func parseModels(stdout string) ([]string, error) {
	text := strings.TrimRight(stdout, "\r\n")
	if text == "" {
		return nil, errors.New("agy models listed no model")
	}
	lines := strings.Split(text, "\n")
	if len(lines) > maximumModels {
		return nil, errors.New("agy models listed too many models")
	}
	seen := make(map[string]bool, len(lines))
	ids := make([]string, 0, len(lines))
	for _, line := range lines {
		id, _, ok := strings.Cut(strings.TrimSuffix(line, "\r"), "\t")
		if !ok || id == "" || len(id) > maximumID || seen[id] {
			return nil, errors.New("agy models listed an invalid line")
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}

// clean is AG-17's `agy conversations clean --yes <id>`.
func (a *Adapter) clean(ctx context.Context, id string) error {
	result, err := a.run(ctx, cleanTimeout, "conversations", "clean", "--yes", id)
	if err != nil {
		return err
	}
	switch {
	case result.ExitCode == 0:
		return nil
	case result.ExitCode == 1 && strings.TrimSpace(result.Stderr) == fmt.Sprintf("Error: conversation %q not found", id):
		return nil
	}
	return &CommandError{Command: "conversations clean", ExitCode: result.ExitCode, Stderr: result.Stderr}
}
