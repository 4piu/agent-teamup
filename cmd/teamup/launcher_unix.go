//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func runCore(path string, args []string) error {
	return syscall.Exec(path, append([]string{path}, args...), os.Environ())
}

func runCoreCommand(command *exec.Cmd) error { return command.Run() }

func launcherPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin", "teamup"), nil
}

func launcherTempPattern() string { return ".teamup-" }
func launcherPathHint(string) string {
	return "Add ~/.local/bin to your PATH to run teamup from anywhere."
}
func publishLauncher(source, target string) error { return os.Rename(source, target) }
func commandBuildEnvironment(*exec.Cmd)           {}
func lockBuildFile(file *os.File, nonblocking bool) error {
	flags := syscall.LOCK_EX
	if nonblocking {
		flags |= syscall.LOCK_NB
	}
	return syscall.Flock(int(file.Fd()), flags)
}

func launcherHelpPath() string { return "~/.local/bin/teamup" }
func removeOldLauncher()       {}

func makeSourceBuildRoot(root string) error { return os.MkdirAll(root, 0o700) }
