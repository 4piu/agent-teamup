package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const setupUsage = "teamup setup [--from DIR | --core SOURCE] [--connect LIST|none]"

var setupConnectors = []string{"claude", "codex", "opencode", "copilot", "antigravity"}

type setupOptions struct {
	install     []string
	connectors  []string
	skipConnect bool
}

func parseSetup(args []string) (setupOptions, error) {
	var options setupOptions
	var connectSet bool
	invalid := usageError("usage: " + setupUsage)
	for i := 0; i < len(args); i += 2 {
		if i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
			return options, invalid
		}
		switch args[i] {
		case "--from", "--core":
			if options.install != nil {
				return options, invalid
			}
			options.install = []string{"install", args[i+1]}
			if args[i] == "--from" {
				options.install = []string{"install", "--from", args[i+1]}
			}
		case "--connect":
			if connectSet {
				return options, invalid
			}
			connectSet = true
			if args[i+1] == "none" {
				options.skipConnect = true
				continue
			}
			options.connectors = strings.Split(args[i+1], ",")
			for index, connector := range options.connectors {
				if !slices.Contains(setupConnectors, connector) || slices.Contains(options.connectors[:index], connector) {
					return options, invalid
				}
			}
		default:
			return options, invalid
		}
	}

	if options.install == nil {
		options.install = []string{"install", "core@latest"}
	}
	if !connectSet {
		for _, connector := range setupConnectors {
			executable := connector
			if connector == "antigravity" {
				executable = "agy"
			}
			if _, err := exec.LookPath(executable); err == nil {
				options.connectors = append(options.connectors, connector)
			}
		}
	}
	return options, nil
}

type setupFailure struct{ error }

func runSetup(args []string) error {
	options, err := parseSetup(args)
	if err != nil {
		return err
	}

	ctx := context.Background()
	selected, err := currentProject()
	initialized := err == nil
	if isNoProject(err) {
		selected, err = project.Init(ctx, ".")
	}
	if err := printSetupResult("Set up this folder", initialized, err); err != nil {
		return err
	}

	installed := toolchain.VerifyCore(selected.Root, corePath(selected.Root)) == nil
	if !installed {
		err = setupChild(options.install...)
	}
	if err := printSetupResult("Install Teamup", installed, err); err != nil {
		return err
	}

	if options.skipConnect {
		fmt.Fprintln(os.Stdout, "– Connect coding tools (skipped)")
	} else {
		launcher, err := os.Executable()
		if err != nil {
			return printSetupResult("Connect coding tools", false, err)
		}
		connected := true
		for _, connector := range options.connectors {
			if cli.ConnectorInstalled(selected, connector, launcher) {
				continue
			}
			connected = false
			if err = setupChild("connector", connector, "install"); err != nil {
				err = fmt.Errorf("%s: %w", connector, err)
				break
			}
		}
		if err := printSetupResult("Connect coding tools", connected, err); err != nil {
			return err
		}
	}

	_, state, err := runtimecore.InspectPassive(ctx, selected.Root)
	if state == runtimecore.PassiveServerAbsent {
		err = setupChild("start")
	}
	if err := printSetupResult("Start the room", state == runtimecore.PassiveServerRunning, err); err != nil {
		return err
	}
	fmt.Fprintln(os.Stdout, cli.RoomRunningLine(selected.Root))
	return nil
}

func printSetupResult(step string, alreadyDone bool, err error) error {
	switch {
	case err != nil:
		fmt.Fprintf(os.Stdout, "✗ %s: %s\n", step, strings.Join(strings.Fields(err.Error()), " "))
		return setupFailure{err}
	case alreadyDone:
		fmt.Fprintf(os.Stdout, "– %s (already done)\n", step)
	default:
		fmt.Fprintf(os.Stdout, "✓ %s\n", step)
	}
	return nil
}

func setupChild(args ...string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if stdout, err := cmd.Output(); err != nil {
		for _, detail := range []string{stderr.String(), string(stdout)} {
			if detail = strings.TrimSpace(detail); detail != "" {
				return errors.New(detail)
			}
		}
		return err
	}
	return nil
}
