// teamup is the standalone, project-aware package manager and launcher.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "teamup: %v\n", err)
		var invalid usageError
		if errors.As(err, &invalid) {
			os.Exit(2)
		}
		os.Exit(4)
	}
}

type usageError string

func (err usageError) Error() string { return string(err) }

func run(args []string) error {
	if len(args) == 0 {
		if noArgTerminal(os.Stdin, os.Stdout) {
			return runTUI()
		}
		_, _ = fmt.Fprint(os.Stdout, commandIndex)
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
	case "protect":
		return runProtect(args[1:])
	case "destroy":
		return runDestroy(args[1:])
	case "enable", "disable":
		return dispatch(append([]string{"plugin"}, args...))
	case "configure":
		return dispatch(args)
	default:
		return dispatch(args)
	}
}

func dispatch(args []string) error {
	selected, err := currentProject()
	if err != nil {
		return fmt.Errorf("project core is unavailable: %w; run 'teamup init' first", err)
	}
	path := corePath(selected.Root)
	if err := toolchain.VerifyCore(selected.Root, path); err != nil {
		return fmt.Errorf("selected core is unavailable or invalid at %s: %w; run 'teamup install' to select one", path, err)
	}
	info, err := management.Probe(path)
	if err != nil {
		return err
	}
	doc, err := toolchain.Read(selected.Root)
	if err != nil {
		return err
	}
	source := "<folder>"
	if doc.Core.Origin.Kind == "dir" && doc.Core.Origin.Path != "" {
		source = doc.Core.Origin.Path
	}
	if err := checkEntryProtocol(info, source); err != nil {
		return err
	}
	managerPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve Teamup manager executable: %w", err)
	}
	if err := os.Setenv("TEAMUP_MANAGER_EXECUTABLE", managerPath); err != nil {
		return fmt.Errorf("pass Teamup manager executable to core: %w", err)
	}
	return syscall.Exec(path, append([]string{path}, args...), os.Environ())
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
	return project.Discover(context.Background(), cwd)
}

func corePath(root string) string {
	return filepath.Join(root, ".teamup", "programs", "core", "teamup-core")
}

func isNoProject(err error) bool {
	var missing *project.NotFoundError
	return errors.As(err, &missing)
}
