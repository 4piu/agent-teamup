// teamup is the standalone, project-aware package manager and launcher.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/cli/commandset"
	"github.com/4piu/agent-teamup/internal/destroy"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func main() {
	os.Exit(runCommand(os.Args[1:]))
}

func runCommand(args []string) int {
	if err := run(args); err != nil {
		var older *olderLauncherRunning
		if errors.As(err, &older) {
			_, _ = fmt.Fprintln(os.Stderr, older)
			return 1
		}
		if len(args) > 0 && args[0] == "update" {
			return updateExitStatus(err, os.Stderr)
		}
		if errors.Is(err, destroy.ErrStateInUse) {
			_, _ = fmt.Fprintln(os.Stderr, err)
			return 1
		}
		var child childExit
		if errors.As(err, &child) {
			return int(child)
		}
		var turnOn installTurnOnError
		if errors.As(err, &turnOn) {
			_, _ = fmt.Fprintln(os.Stderr, turnOn.Error())
			return 1
		}
		var journalErr *toolchain.PendingTurnOnFileError
		if errors.As(err, &journalErr) {
			_, _ = fmt.Fprintln(os.Stderr, journalErr)
			return 1
		}
		var setup setupFailure
		if errors.As(err, &setup) {
			return 1
		}
		var unknown unknownCommandError
		if errors.As(err, &unknown) {
			_, _ = fmt.Fprintln(os.Stderr, err)
			return 2
		}
		_, _ = fmt.Fprintf(os.Stderr, "teamup: %v\n", err)
		var invalid usageError
		if errors.As(err, &invalid) {
			return 2
		}
		return 4
	}
	return 0
}

type olderLauncherRunning struct{ path string }

func (err *olderLauncherRunning) Error() string {
	return fmt.Sprintf("An older teamup is still running from %s; close it (for example a teamup open window) and try again.", err.path)
}

type usageError string

func (err usageError) Error() string { return string(err) }

type unknownCommandError struct{ name string }

func (err unknownCommandError) Error() string { return commandset.Unknown(err.name) }
func (err unknownCommandError) Unwrap() error { return usageError(err.Error()) }

func run(args []string) error {
	if len(args) == 0 {
		if noArgTerminal(os.Stdin, os.Stdout) {
			return runTUI()
		}
		writePlainStatus(os.Stdout)
		return nil
	}
	switch args[0] {
	case "help", "--help", "-h":
		return runHelp(args[1:])
	case "version":
		return runVersion(args[1:])
	case "self-update":
		return runSelfUpdate(args[1:])
	case "licenses":
		return runLicenses(args[1:])
	case "init":
		return runInit(args[1:])
	case "install":
		return runInstall(args[1:])
	case "channel":
		return runChannel(args[1:], os.Stdout)
	case "setup":
		return runSetup(args[1:])
	case "update":
		return runUpdate(args[1:])
	case "status":
		if len(args) == 1 || len(args) == 2 && args[1] == "--json" {
			return runStatusWithNotice(args)
		}
		return dispatch(args)
	case "web":
		if code := runWebCommand(args[1:], os.Stdout, os.Stderr); code != 0 {
			return childExit(code)
		}
		return nil
	case "open":
		return runWebOpen(args)
	case "delete":
		return runDestroy(args[1:])
	case "server":
		if len(args) == 1 || args[1] != "ensure" {
			name := args[0]
			if len(args) > 1 {
				name += " " + args[1]
			}
			return unknownCommandError{name}
		}
		return dispatch(args)
	case "__server-child", "__management", "__test":
		return dispatch(args)
	default:
		if strings.ContainsRune(args[0], ' ') || !commandset.Has(args[0]) {
			return unknownCommandError{args[0]}
		}
		return dispatch(args)
	}
}

const installerCurrentFolder = "TEAMUP_INSTALLER_CURRENT_FOLDER"

func dispatch(args []string) error {
	if err := moveBeforeCore(args[0]); err != nil {
		return err
	}
	path, err := prepareCore()
	if err != nil {
		return err
	}
	// The installer selection belongs to the launcher, not the room process.
	_ = os.Unsetenv(installerCurrentFolder)
	if operatorRoomCommand(args) {
		root, err := pendingTurnOnProject()
		if err != nil {
			return err
		}
		if root != "" {
			if code := cli.RunLauncherOperator(root, path, args, os.Stdin, os.Stdout, os.Stderr); code != 0 {
				return childExit(code)
			}
			return nil
		}
	}
	return runCore(path, args)
}

func operatorRoomCommand(args []string) bool {
	switch args[0] {
	case "start", "server", "open", "backup", "agent", "service",
		"inbox", "send", "history", "channels", "show", "seen", "members", "presence",
		"watch", "snapshot", "attachments", "remove-attachment", "delete-channel", "dismiss":
		return true
	case "plugin":
		if len(args) > 1 {
			switch args[1] {
			case "status", "enable", "disable", "stop", "restart":
				return true
			}
		}
	case "config":
		return len(args) > 1 && args[1] != "path"
	}
	return false
}

func pendingTurnOnProject() (string, error) {
	selected, err := currentProject()
	if err != nil {
		return "", err
	}
	pending, err := toolchain.PendingTurnOns(selected.Root)
	if err != nil {
		return "", installTurnOnError{&toolchain.PendingTurnOnFileError{Err: err}}
	}
	if len(pending) == 0 {
		return "", nil
	}
	return selected.Root, nil
}

// prepareCore checks the project's selected core and returns its path, with
// the manager's own path passed to it in the environment.
func prepareCore() (string, error) {
	selected, err := currentProject()
	if err != nil {
		return "", fmt.Errorf(`project core is unavailable: %w; run "teamup setup" first`, err)
	}
	pinned := corePath(selected.Root)
	path, err := toolchain.CoreForLaunch(selected.Root, pinned)
	if err != nil {
		return "", fmt.Errorf("selected core is unavailable or invalid at %s: %w; run 'teamup install' to select one", pinned, err)
	}
	info, err := management.Probe(path)
	if err != nil {
		return "", err
	}
	doc, err := toolchain.Read(selected.Root)
	if err != nil {
		return "", err
	}
	source := "<folder>"
	if doc.Core.Origin.Kind == "dir" && doc.Core.Origin.Path != "" {
		source = doc.Core.Origin.Path
	}
	if err := checkEntryProtocol(info, source); err != nil {
		return "", err
	}
	managerPath, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve Teamup manager executable: %w", err)
	}
	if err := os.Setenv("TEAMUP_MANAGER_EXECUTABLE", managerPath); err != nil {
		return "", fmt.Errorf("pass Teamup manager executable to core: %w", err)
	}
	return path, nil
}

func checkEntryProtocol(info management.Info, source string) error {
	minimum, err := management.RequiredCoreEntryProtocol()
	if err != nil {
		return err
	}
	if management.EntryProtocol < info.MinEntryProtocol {
		return fmt.Errorf("This project needs a newer teamup command. Run: teamup self-update --from %s.", source)
	}
	if info.EntryProtocol < minimum {
		return fmt.Errorf("This project's Teamup is older than this teamup command supports. Reinstall it: teamup install --from %s.", source)
	}
	return nil
}

func currentProject() (project.Project, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return project.Project{}, err
	}
	if os.Getenv(installerCurrentFolder) != "1" {
		return project.Discover(context.Background(), cwd)
	}

	root, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return project.Project{}, err
	}
	path := filepath.Join(root, ".teamup", "project.json")
	binding, err := project.ReadBinding(path)
	if errors.Is(err, os.ErrNotExist) {
		return project.Project{}, &project.NotFoundError{Start: root}
	}
	if err != nil {
		return project.Project{}, err
	}
	return project.Project{Root: root, BindingPath: path, Binding: binding}, nil
}

func corePath(root string) string {
	return filepath.Join(root, ".teamup", "programs", "core", toolchain.ProgramName("teamup-core"))
}

func isNoProject(err error) bool {
	var missing *project.NotFoundError
	return errors.As(err, &missing)
}
