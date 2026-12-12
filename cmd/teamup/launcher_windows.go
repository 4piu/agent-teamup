package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func runCore(path string, args []string) error {
	command := exec.Command(path, args...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	return runCoreCommand(command)
}

func runCoreCommand(command *exec.Cmd) error {
	// The console sends Ctrl+C to both processes. Keep the launcher alive
	// so that the core can handle it and return its own exit status.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	if err := parentexit.StartOwned(command, nil, true, (*exec.Cmd).Start); err != nil {
		return err
	}
	if err := parentexit.WaitOwned(command); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return childExit(exit.ExitCode())
		}
		return err
	}
	return nil
}

func launcherPath() (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" || !filepath.IsAbs(base) {
		return "", errors.New("LOCALAPPDATA must name an absolute directory")
	}
	return filepath.Join(base, "Programs", "Teamup", "bin", "teamup.exe"), nil
}

func launcherTempPattern() string { return ".teamup-*.exe" }
func launcherPathHint(target string) string {
	return fmt.Sprintf("Add %s to your PATH to run teamup from anywhere.", filepath.Dir(target))
}
func commandBuildEnvironment(command *exec.Cmd) {
	command.Env = append(command.Environ(), "CGO_ENABLED=0")
}
func lockBuildFile(file *os.File, nonblocking bool) error {
	return localruntime.LockFile(file, true, nonblocking)
}

func publishLauncher(source, target string) error {
	old := filepath.Join(filepath.Dir(target), "teamup.old.exe")
	oldPath, err := windows.UTF16PtrFromString(old)
	if err != nil {
		return err
	}
	targetPath, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	sourcePath, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
			errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			if info, statErr := os.Lstat(old); statErr == nil && info.Mode().IsRegular() {
				return &olderLauncherRunning{path: old}
			}
		}
		return err
	}
	flags := uint32(windows.MOVEFILE_REPLACE_EXISTING | windows.MOVEFILE_WRITE_THROUGH)
	err = windows.MoveFileEx(targetPath, oldPath, flags)
	if err != nil && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return err
	}
	hadTarget := err == nil
	if err := windows.MoveFileEx(sourcePath, targetPath, flags); err != nil {
		if hadTarget {
			return errors.Join(err, windows.MoveFileEx(oldPath, targetPath, flags))
		}
		return err
	}
	return nil
}

func launcherHelpPath() string { return `%LOCALAPPDATA%\Programs\Teamup\bin\teamup.exe` }

func removeOldLauncher() {
	if target, err := launcherPath(); err == nil {
		_ = os.Remove(filepath.Join(filepath.Dir(target), "teamup.old.exe"))
	}
}

func makeSourceBuildRoot(root string) error {
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		return err
	}
	return project.MakePrivateDirectoryIfAbsent(root)
}
