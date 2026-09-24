package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func main() {
	if requiresProjectPin(os.Args[1:]) {
		if err := verifySelectedInvocation(); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "teamup: project executable: %v\n", err)
			os.Exit(cli.ExitUnavailable)
		}
	}
	os.Exit(cli.Run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func requiresProjectPin(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "server", "chat", "connector", "plugin", "webui", "service", "destroy":
		return true
	default:
		return false
	}
}

func verifySelectedInvocation() error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	selected, err := project.Discover(context.Background(), cwd)
	if err != nil {
		return fmt.Errorf("discover project: %w", err)
	}
	pinned := filepath.Join(selected.Root, ".teamup", "bin", "teamup")
	invoked, err := os.Executable()
	if err != nil {
		return err
	}
	pinnedInfo, err := os.Lstat(pinned)
	if err != nil {
		return fmt.Errorf("selected executable is unavailable: %w", err)
	}
	invokedInfo, err := os.Stat(invoked)
	if err != nil {
		return err
	}
	if !pinnedInfo.Mode().IsRegular() || !os.SameFile(pinnedInfo, invokedInfo) {
		return fmt.Errorf("invoke %s for project commands", pinned)
	}
	if err := toolchain.VerifyCore(selected.Root, pinned); err != nil {
		return fmt.Errorf("selected executable is invalid: %w", err)
	}
	return nil
}
