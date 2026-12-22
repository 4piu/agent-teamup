package codex

import (
	"context"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"io"
	"os"
	"path/filepath"
	"time"
)

// LaunchUnix starts one manager-owned App Server with a private Unix
// WebSocket listener and connects Teamup's controller to it. The process is
// never detached; closing the controller stops the process and removes the
// endpoint directory.
func LaunchUnix(ctx context.Context, options LaunchOptions) (_ *Controller, launchErr error) {
	started := false
	var processIdentity nativeprocess.Identity
	defer func() { launchErr = nativeprocess.WrapLaunchError(launchErr, started, processIdentity) }()
	if options.Executable == "" || (options.Directory != "" && !filepath.IsAbs(options.Directory)) {
		return nil, errors.New("executable and absolute launch directory are required")
	}
	if options.CloseGrace <= 0 {
		options.CloseGrace = 2 * time.Second
	}
	if options.CloseGrace > 30*time.Second {
		return nil, errors.New("close grace exceeds 30 seconds")
	}
	if options.ConnectTimeout <= 0 {
		options.ConnectTimeout = 2 * time.Second
	}
	if options.ConnectTimeout > 30*time.Second {
		return nil, errors.New("connect timeout exceeds 30 seconds")
	}
	expectedVersion := options.ExpectedVersion

	runtimeDirectory, socketPath, err := createUnixRuntimeDirectory()
	if err != nil {
		return nil, err
	}
	cleanup := func() error { return cleanupUnixRuntimeDirectory(runtimeDirectory, socketPath) }
	retained := false
	defer func() {
		if !retained {
			_ = cleanup()
		}
	}()

	args := append([]string(nil), options.Args...)
	args = append(args, "--listen", "unix://"+socketPath)
	cmd := nativeprocess.NewCommand(options.Executable, args...)
	cmd.Dir = options.Directory
	if len(options.Environment) > 0 {
		cmd.Env = append([]string(nil), options.Environment...)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	controller := newController(nil, expectedVersion, options.CloseGrace, false)
	stderrCapture, err := nativeprocess.CaptureStderr(cmd.Cmd, controller.stderr)
	if err != nil {
		return nil, err
	}
	controller.cmd = cmd
	controller.usage = options.Usage
	controller.usageUnauthorized = options.UsageUnauthorized
	controller.unixSocketPath = socketPath
	controller.terminateOnClose = true
	controller.ignoreSharedUserInput.Store(true)
	if err = cmd.Start(); err != nil {
		stderrCapture.Abort()
		return nil, err
	}
	started = true
	stderrCapture.Started()
	processIdentity, _ = nativeprocess.LocalObserver().Capture(cmd.PID())
	go func() { _, _ = io.Copy(io.Discard, stdout) }()
	go func() {
		waitErr := cmd.Wait()
		stderrCapture.Finish()
		controller.exit = &nativeprocess.ProcessExit{Wait: waitErr, Stderr: controller.stderr.String()}
		cleanupErr := cleanup()
		terminalErr := waitErr
		if terminalErr == nil {
			terminalErr = io.EOF
		}
		if cleanupErr != nil {
			terminalErr = errors.Join(terminalErr, cleanupErr)
		}
		controller.fail(terminalErr)
		controller.wait <- errors.Join(waitErr, cleanupErr)
		close(controller.wait)
		close(controller.done)
	}()
	retained = true
	defer func() {
		if launchErr != nil {
			nativeprocess.WaitForCleanup(ctx, func() { _ = controller.Close(ctx) })
		}
	}()

	if err = waitForPrivateUnixSocket(ctx, socketPath, controller.Done()); err != nil {
		return nil, controller.EndedWith(ctx, fmt.Errorf("wait for App Server Unix socket: %w", err))
	}
	transport, err := dialUnixWebSocket(ctx, socketPath, options.ConnectTimeout)
	if err != nil {
		return nil, controller.EndedWith(ctx, err)
	}
	controller.transport = transport
	go controller.readLoop()
	if err = controller.initialize(ctx); err != nil {
		return nil, controller.EndedWith(ctx, err)
	}
	return controller, nil
}

func waitForPrivateUnixSocket(ctx context.Context, socketPath string, processDone <-chan struct{}) error {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := protectSocketWhenReady(socketPath)
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-processDone:
			return errors.New("App Server exited before creating its Unix socket")
		case <-ticker.C:
		}
	}
}

func cleanupUnixRuntimeDirectory(directory, socketPath string) error {
	var result error
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		result = errors.Join(result, err)
	}
	if err := os.Remove(directory); err != nil && !errors.Is(err, os.ErrNotExist) {
		result = errors.Join(result, err)
	}
	return result
}
