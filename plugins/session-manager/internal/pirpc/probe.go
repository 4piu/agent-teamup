package pirpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Probe performs version, state, and thinking-level queries only. It uses
// --no-session and --offline, creates no persisted conversation, and never
// asks a model to run.
func Probe(ctx context.Context, options ProbeOptions) (Observation, error) {
	if options.Executable == "" || !filepath.IsAbs(options.Directory) || filepath.Clean(options.Directory) != options.Directory {
		return Observation{}, errors.New("Pi probe requires an executable and canonical absolute directory")
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	if timeout > 30*time.Second {
		return Observation{}, errors.New("Pi probe timeout exceeds 30 seconds")
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	version, err := executableVersion(probeCtx, options)
	if err != nil {
		return Observation{}, err
	}
	if version != PinnedVersion {
		return Observation{}, fmt.Errorf("Pi version must be exactly %s (got %s)", PinnedVersion, version)
	}
	controller, err := launchProbe(probeCtx, options)
	if err != nil {
		return Observation{}, err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		_ = controller.Close(closeCtx)
	}()
	state, err := controller.GetState(probeCtx)
	if err != nil {
		return Observation{}, err
	}
	levels, err := controller.AvailableThinkingLevels(probeCtx)
	if err != nil {
		return Observation{}, err
	}
	return Observation{Version: version, State: state, ThinkingLevels: levels}, nil
}

func launchProbe(ctx context.Context, options ProbeOptions) (*Controller, error) {
	// Probe needs the same transport but deliberately bypasses Launch's managed
	// persisted-session identity check.
	arguments := append([]string(nil), options.ArgumentPrefix...)
	arguments = append(arguments, "--mode", "rpc", "--no-session", "--approve", "--offline")
	return launchRaw(ctx, options.Executable, arguments, options.Directory, options.Environment, time.Second)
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
		return "", fmt.Errorf("read Pi version: %w", err)
	}
	if stdout.Len() > 256 || stderr.Len() > 4096 || strings.TrimSpace(stderr.String()) != "" {
		return "", errors.New("Pi version output is invalid")
	}
	return strings.TrimSpace(stdout.String()), nil
}

func launchRaw(ctx context.Context, executable string, arguments []string, directory string, environment []string, closeGrace time.Duration) (*Controller, error) {
	command := exec.Command(executable, arguments...)
	command.Dir = directory
	if environment != nil {
		command.Env = append([]string(nil), environment...)
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdin, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := command.StderrPipe()
	if err != nil {
		return nil, err
	}
	controller := &Controller{cmd: command, stdin: stdin, nextID: 1, pending: make(map[string]chan response), eventChange: make(chan struct{}), done: make(chan struct{}), wait: make(chan error, 1), stderr: &boundedBuffer{limit: maximumStderr}, closeGrace: closeGrace}
	if err = command.Start(); err != nil {
		return nil, err
	}
	go func() { _, _ = io.Copy(controller.stderr, stderr) }()
	readDone := make(chan struct{})
	go func() { controller.readLoop(stdout); close(readDone) }()
	go func() {
		<-readDone
		waitErr := command.Wait()
		controller.mu.Lock()
		if controller.terminal == nil {
			controller.terminal = waitErr
		}
		controller.mu.Unlock()
		controller.wait <- waitErr
		close(controller.wait)
		close(controller.done)
	}()
	select {
	case <-ctx.Done():
		_ = controller.stopAfterFailedLaunch()
		return nil, ctx.Err()
	default:
		return controller, nil
	}
}
