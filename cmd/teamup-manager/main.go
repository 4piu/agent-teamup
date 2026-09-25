// teamup is a project-aware launcher. The adjacent teamup-core is used only
// before a project has selected its own core, or for bootstrap-only commands.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func main() {
	path, err := selectExecutable(os.Args[1:])
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "teamup: %v\n", err)
		os.Exit(4)
	}
	if err := syscall.Exec(path, append([]string{path}, os.Args[1:]...), os.Environ()); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "teamup: launch %s: %v\n", path, err)
		os.Exit(4)
	}
}

func selectExecutable(args []string) (string, error) {
	manager, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate manager: %w", err)
	}
	bootstrap := filepath.Join(filepath.Dir(manager), "teamup-core")
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	start := cwd
	if len(args) == 2 && args[0] == "init" {
		start = args[1]
	}
	selected, err := project.Discover(context.Background(), start)
	if err != nil {
		var missing *project.NotFoundError
		if errors.As(err, &missing) {
			return verifyBootstrap(manager, bootstrap)
		}
		return "", fmt.Errorf("discover project: %w", err)
	}
	pinned := filepath.Join(selected.Root, ".teamup", "bin", "teamup-core")
	if _, err := os.Lstat(pinned); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inspect selected core at %s: %w", pinned, err)
		}
		if _, pinErr := os.Lstat(toolchain.Path(selected.Root)); pinErr == nil {
			return "", fmt.Errorf("selected core is unavailable at %s: %w", pinned, err)
		} else if !errors.Is(pinErr, os.ErrNotExist) {
			return "", fmt.Errorf("inspect project pin: %w", pinErr)
		}
		if len(args) == 0 || !requiresPin(args[0]) || args[0] == "destroy" {
			return verifyBootstrap(manager, bootstrap)
		}
		return "", fmt.Errorf("selected core is unavailable at %s: %w", pinned, err)
	}
	if err := toolchain.VerifyCore(selected.Root, pinned); err != nil {
		return "", fmt.Errorf("selected core is invalid at %s: %w", pinned, err)
	}
	return pinned, nil
}

func requiresPin(command string) bool {
	switch command {
	case "server", "chat", "connector", "plugin", "webui", "service", "destroy":
		return true
	default:
		return false
	}
}

func verifyBootstrap(manager, bootstrap string) (string, error) {
	info, err := os.Lstat(bootstrap)
	if err != nil {
		return "", fmt.Errorf("bootstrap core is unavailable at %s: %w", bootstrap, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 || info.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("bootstrap core at %s must be a safe regular executable", bootstrap)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) {
		return "", fmt.Errorf("bootstrap core at %s must be owned by the current user", bootstrap)
	}
	managerInfo, err := os.Stat(manager)
	if err != nil {
		return "", err
	}
	if os.SameFile(managerInfo, info) {
		return "", errors.New("bootstrap core resolves to the manager")
	}
	return bootstrap, nil
}
