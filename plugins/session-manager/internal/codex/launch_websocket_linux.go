//go:build linux

package codex

import (
	"context"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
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
	cmd := exec.Command(options.Executable, args...)
	cmd.Dir = options.Directory
	if len(options.Environment) > 0 {
		cmd.Env = append([]string(nil), options.Environment...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	controller := newController(nil, expectedVersion, options.CloseGrace, false)
	controller.cmd = cmd
	controller.usage = options.Usage
	controller.usageUnauthorized = options.UsageUnauthorized
	controller.unixSocketPath = socketPath
	controller.terminateOnClose = true
	controller.ignoreSharedUserInput.Store(true)
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	started = true
	processIdentity, _ = nativeprocess.LocalObserver().Capture(cmd.Process.Pid)
	go func() { _, _ = io.Copy(io.Discard, stdout) }()
	go func() { _, _ = io.Copy(controller.stderr, stderr) }()
	go func() {
		waitErr := cmd.Wait()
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

	if err = waitForPrivateUnixSocket(ctx, socketPath, controller.Done()); err != nil {
		_ = controller.Close(context.Background())
		return nil, fmt.Errorf("wait for App Server Unix socket: %w", err)
	}
	transport, err := dialUnixWebSocket(ctx, socketPath, options.ConnectTimeout)
	if err != nil {
		_ = controller.Close(context.Background())
		return nil, err
	}
	controller.transport = transport
	go controller.readLoop()
	if err = controller.initialize(ctx); err != nil {
		_ = controller.Close(context.Background())
		return nil, err
	}
	return controller, nil
}

func createUnixRuntimeDirectory() (string, string, error) {
	directory, err := os.MkdirTemp("", "tu-sm-codex-ws.")
	if err != nil {
		return "", "", errors.New("create private Codex App Server directory")
	}
	if err = os.Chmod(directory, 0o700); err != nil {
		_ = os.Remove(directory)
		return "", "", errors.New("protect Codex App Server directory")
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil || !filepath.IsAbs(resolved) || filepath.Clean(resolved) != resolved {
		_ = os.Remove(directory)
		return "", "", errors.New("canonicalize Codex App Server directory")
	}
	socketPath := filepath.Join(resolved, "app.sock")
	if len(socketPath) > maximumUnixSocketPath {
		_ = os.Remove(resolved)
		return "", "", errors.New("Codex App Server socket path is too long")
	}
	return resolved, socketPath, nil
}

func waitForPrivateUnixSocket(ctx context.Context, socketPath string, processDone <-chan struct{}) error {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		info, err := os.Lstat(socketPath)
		switch {
		case err == nil:
			if !ownedByCurrentUser(info) {
				return errors.New("App Server endpoint is not owned by the current user")
			}
			if info.Mode()&os.ModeSocket == 0 && info.Mode()&os.ModeSymlink == 0 {
				return errors.New("App Server endpoint is not a Unix socket or private socket link")
			}
			if info.Mode()&os.ModeSymlink != 0 {
				// Do not chmod a link target before validating it. Codex's
				// private daemon socket is already created with private mode.
				return validatePrivateUnixSocket(socketPath)
			}
			if err = os.Chmod(socketPath, 0o600); err != nil {
				return errors.New("protect App Server Unix socket")
			}
			return validatePrivateUnixSocket(socketPath)
		case !errors.Is(err, os.ErrNotExist):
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
