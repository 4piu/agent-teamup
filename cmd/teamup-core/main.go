package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/cli/commandset"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func main() {
	if commandset.RefuseConnector(os.Args[1:]) {
		_, _ = fmt.Fprintln(os.Stderr, commandset.WindowsConnectorRefusal)
		os.Exit(cli.ExitFailure)
	}
	if len(os.Args) > 1 && os.Args[1] == "__management" {
		if err := runManagement(os.Args[2:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "teamup-core management: %v\n", err)
			os.Exit(cli.ExitFailure)
		}
		return
	}
	if requiresProjectPin(os.Args[1:]) {
		if err := verifySelectedInvocation(os.Args[1:]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "teamup: project executable: %v\n", err)
			os.Exit(cli.ExitUnavailable)
		}
	}
	os.Exit(cli.Run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func runManagement(args []string) error {
	if len(args) == 1 && args[0] == "info" {
		return json.NewEncoder(os.Stdout).Encode(management.CurrentCore(plugins.PluginProtocolVersion))
	}
	if len(args) == 2 && args[0] == "check-plugin-unreferenced" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		selected, err := project.Discover(context.Background(), cwd)
		if err != nil {
			return err
		}
		return plugins.NewProjectReferenceChecker(selected.Root, selected.Binding.ProjectID).
			CheckPluginUnreferenced(context.Background(), args[1])
	}
	return errors.New("unknown management command")
}

func requiresProjectPin(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "server":
		return len(args) > 1 && args[1] == "ensure"
	case "start", "stop", "status", "inbox", "send", "history", "channels", "show", "seen", "members", "presence", "watch", "snapshot", "attachments", "remove-attachment", "delete-channel", "dismiss", "connector", "plugin", "open", "service", "delete", "backup":
		return true
	default:
		return false
	}
}

func verifySelectedInvocation(args []string) error {
	start, managed, err := cli.ManagedConnectorProject(args)
	if err != nil {
		return err
	}
	if !managed {
		start, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	selected, err := project.Discover(context.Background(), start)
	if err != nil {
		return fmt.Errorf("discover project: %w", err)
	}
	pinned := filepath.Join(selected.Root, ".teamup", "programs", "core", toolchain.ProgramName("teamup-core"))
	if args[0] == "delete" {
		unselected, err := unselectedInitOnlyProject(selected.Root, pinned)
		if err != nil {
			return err
		}
		if unselected {
			return nil
		}
	}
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
	if !pinnedInfo.Mode().IsRegular() || (!os.SameFile(pinnedInfo, invokedInfo) && !toolchain.IsVerifiedCoreCopy(selected.Root, selected.Binding.ProjectID, invoked)) {
		return fmt.Errorf("invoke %s for project commands", pinned)
	}
	if err := toolchain.VerifyCore(selected.Root, pinned); err != nil {
		return fmt.Errorf("selected executable is invalid: %w", err)
	}
	return nil
}

// An initialized project has no selected binary yet. It may be destroyed
// with the initiating executable, but the exception must not apply to a
// partial installation or a project with room/runtime state.
func unselectedInitOnlyProject(root, pinned string) (bool, error) {
	for _, path := range []string{
		toolchain.Path(root), pinned,
		filepath.Join(root, ".teamup", "data", "room.sqlite3"),
		filepath.Join(root, ".teamup", "data", "room.sqlite3-wal"),
		filepath.Join(root, ".teamup", "data", "room.sqlite3-shm"),
		filepath.Join(root, ".teamup", "data", "room.sqlite3-journal"),
		filepath.Join(root, ".teamup", "run", "runtime.json"),
		filepath.Join(root, ".teamup", "plugin-bundles.json"),
	} {
		if _, err := os.Lstat(path); err == nil {
			return false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("inspect project selection: %w", err)
		}
	}
	return true, nil
}
