package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const setupUsage = "teamup setup [--from DIR | --core SOURCE] [--plugins LIST|none] [--connect LIST|none] [--yes]"
const setupFolderStep = "Set up this folder"

var setupConnectors = []string{"claude", "codex", "opencode", "copilot", "antigravity"}

var setupConnectorNames = map[string]string{
	"claude": "Claude Code", "codex": "Codex", "opencode": "OpenCode",
	"copilot": "Copilot", "antigravity": "Antigravity",
}

var setupPlugins = []struct {
	option, name, step, label string
}{
	{"webui", "webui", "Install Web UI", "Web UI (the page you use in a browser)"},
	{"agents", "session-manager", "Install Agent manager", "Agent manager (starts and runs agents for you)"},
}

type setupOptions struct {
	install             []string
	plugins, connectors []string
	yes                 bool
}

func parseSetup(args []string) (setupOptions, error) {
	var options setupOptions
	seen := map[string]bool{}
	invalid := usageError("usage: " + setupUsage)
	for i := 0; i < len(args); i++ {
		flag := args[i]
		if seen[flag] {
			return options, invalid
		}
		seen[flag] = true
		if flag == "--yes" {
			options.yes = true
			continue
		}
		if i+1 == len(args) {
			return options, invalid
		}
		i++
		value := args[i]
		if value == "" || strings.HasPrefix(value, "--") {
			return options, invalid
		}
		switch flag {
		case "--from", "--core":
			if options.install != nil {
				return options, invalid
			}
			options.install = []string{"install", value}
			if flag == "--from" {
				options.install = []string{"install", "--from", value}
			}
		case "--plugins", "--connect":
			allowed := setupConnectors
			target := &options.connectors
			if flag == "--plugins" {
				allowed = []string{"webui", "agents"}
				target = &options.plugins
			}
			*target = []string{}
			if value == "none" {
				continue
			}
			for _, item := range strings.Split(value, ",") {
				if !slices.Contains(allowed, item) || slices.Contains(*target, item) {
					return options, invalid
				}
				*target = append(*target, item)
			}
		default:
			return options, invalid
		}
	}
	return options, nil
}

func askSetupQuestion(input *bufio.Reader, out io.Writer, question string, defaultYes bool) bool {
	for {
		fmt.Fprintln(out, question)
		line, err := input.ReadString('\n')
		if err != nil {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "":
			return defaultYes
		case "y", "yes":
			return true
		case "n", "no":
			return false
		}
	}
}

func (o *setupOptions) choose(out io.Writer, interactive bool, installedPlugins map[string]toolchain.Plugin, installedConnector, onPath func(string) bool, check func([]setupChoice) error) error {
	type candidate struct {
		id     string
		target *[]string
		row    int
	}
	var candidates []candidate
	var rows []setupChoice
	add := func(id, label string, target *[]string, installed bool) {
		row := -1
		if interactive && !o.yes && !installed {
			row = len(rows)
			rows = append(rows, setupChoice{label: label, selected: true})
		}
		candidates = append(candidates, candidate{id: id, target: target, row: row})
	}
	if o.plugins == nil {
		for _, plugin := range setupPlugins {
			_, installed := installedPlugins["teamup."+plugin.name]
			add(plugin.option, plugin.label, &o.plugins, installed)
		}
	}
	if o.connectors == nil {
		for _, id := range setupConnectors {
			if onPath(id) {
				add(id, "Connect "+setupConnectorNames[id], &o.connectors, installedConnector(id))
			}
		}
	}
	if len(rows) != 0 {
		if err := check(rows); err != nil {
			return err
		}
		for _, row := range rows {
			if row.selected {
				fmt.Fprintf(out, "√ %s\n", row.label)
			} else {
				fmt.Fprintf(out, "– %s (not chosen)\n", row.label)
			}
		}
	}
	for _, item := range candidates {
		if item.row < 0 || rows[item.row].selected {
			*item.target = append(*item.target, item.id)
		}
	}
	return nil
}

type setupFailure struct{ error }

func runSetup(args []string) error {
	_, err := runSetupWithInput(args, bufio.NewReader(os.Stdin), noArgTerminal(os.Stdin, os.Stdout))
	return err
}

func runSetupWithInput(args []string, input *bufio.Reader, interactive bool) (bool, error) {
	options, err := parseSetup(args)
	if err != nil {
		return false, err
	}

	if _, err := readChannel(); err != nil {
		return false, err
	}

	ctx := context.Background()
	selected, projectErr := currentProject()
	initialized := projectErr == nil
	out := os.Stdout
	if !initialized && !isNoProject(projectErr) {
		return false, printSetupResult(out, setupFolderStep, false, projectErr)
	}
	var doc toolchain.Document
	var pinErr error = os.ErrNotExist
	if initialized {
		doc, pinErr = toolchain.Read(selected.Root)
	}
	launcher, launcherErr := os.Executable()
	connectorInstalled := func(id string) bool {
		return launcherErr == nil && selected.Root != "" && cli.ConnectorInstalled(selected, id, launcher)
	}
	err = options.choose(out, interactive, doc.Plugins, connectorInstalled, func(id string) bool {
		if id == "antigravity" {
			id = "agy"
		}
		_, err := exec.LookPath(id)
		return err == nil
	}, func(rows []setupChoice) error {
		return runSetupChecklist(os.Stdin, out, input, rows)
	})
	if errors.Is(err, errSetupCancelled) {
		fmt.Fprintln(out, "Nothing changed.")
		return false, setupFailure{err}
	}
	if err != nil {
		return false, printSetupResult(out, "Choose what to set up", false, err)
	}

	if !initialized {
		selected, projectErr = project.Init(ctx, ".")
	}
	if err := printSetupResult(out, setupFolderStep, initialized, projectErr); err != nil {
		return false, err
	}

	installed := toolchain.VerifyCore(selected.Root, corePath(selected.Root)) == nil
	err = setupCore(options, installed, pinErr)
	if err := printSetupResult(out, "Install Teamup", installed, err); err != nil {
		return false, err
	}

	for _, plugin := range setupPlugins {
		_, installed := doc.Plugins["teamup."+plugin.name]
		chosen := slices.Contains(options.plugins, plugin.option)
		if err := runSetupPlugin(out, plugin.step, plugin.name, installed, chosen, setupChild); err != nil {
			return false, err
		}
	}

	// The first connector install or accepted start attempts the release move.
	moveForSetup := sync.OnceValue(func() error { return moveBeforeCore("start") })
	runCore := func(args ...string) (string, error) {
		if err := moveForSetup(); err != nil {
			return "", err
		}
		return setupCoreChildOutput(args...)
	}

	if len(options.connectors) == 0 {
		fmt.Fprintln(out, "– Connect coding tools (skipped)")
	} else {
		if launcherErr != nil {
			return false, printSetupResult(out, "Connect coding tools", false, launcherErr)
		}
		connected := true
		for _, connector := range options.connectors {
			if connectorInstalled(connector) {
				continue
			}
			connected = false
			if _, err = runCore("connector", connector, "install"); err != nil {
				err = fmt.Errorf("%s: %w", connector, err)
				break
			}
		}
		if err := printSetupResult(out, "Connect coding tools", connected, err); err != nil {
			return false, err
		}
	}

	roomStatus, state, _ := runtimecore.InspectPassive(ctx, selected.Root)
	var startOutput string
	if state != runtimecore.PassiveServerRunning {
		if interactive && !options.yes && !askSetupQuestion(input, out, "Start the room now? [Y/n]", true) {
			fmt.Fprintln(out, "– Start the room (not chosen)")
			fmt.Fprintln(out, "Teamup is set up. Start the room with: teamup start")
			return false, nil
		}
		startOutput, err = runCore("start")
	} else {
		err = cli.ApplyPendingTurnOns(ctx, selected.Root, roomStatus.SocketPath, nil)
	}
	if err := printSetupResult(out, "Start the room", state == runtimecore.PassiveServerRunning, err); err != nil {
		return false, err
	}
	if strings.HasPrefix(startOutput, cli.RoomJobNotice+"\n") {
		fmt.Fprintln(out, cli.RoomJobNotice)
	}
	fmt.Fprintln(out, cli.RoomRunningLine(ctx, selected.Root))
	return true, nil
}

func setupCore(options setupOptions, installed bool, pinErr error) error {
	if pinErr != nil && !errors.Is(pinErr, os.ErrNotExist) {
		return pinErr
	}
	if installed {
		return nil
	}
	if options.install == nil {
		options.install = []string{"install", "core@latest"}
	}
	return setupChild(options.install...)
}

func runSetupPlugin(out io.Writer, step, name string, installed, chosen bool, run func(...string) error) error {
	switch {
	case installed:
		return printSetupResult(out, step, true, nil)
	case chosen:
		return printSetupResult(out, step, false, run("install", name+"@latest"))
	default:
		fmt.Fprintf(out, "– %s (skipped)\n", step)
		return nil
	}
}

func printSetupResult(out io.Writer, step string, alreadyDone bool, err error) error {
	switch {
	case err != nil:
		reason := err.Error()
		if step == setupFolderStep {
			reason = setupFolderFailureReason(err)
		}
		fmt.Fprintf(out, "× %s: %s\n", step, strings.Join(strings.Fields(reason), " "))
		fmt.Fprintln(out, "Setup stopped here. Run teamup again to continue.")
		return setupFailure{err}
	case alreadyDone:
		fmt.Fprintf(out, "– %s (already done)\n", step)
	default:
		fmt.Fprintf(out, "√ %s\n", step)
	}
	return nil
}

func setupFolderFailureReason(err error) string {
	permissionDenied := errors.Is(err, fs.ErrPermission)
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		if permissionDenied {
			return fmt.Sprintf("can't write in %s (permission denied)", pathErr.Path)
		}
		return fmt.Sprintf("can't use %s (%v)", pathErr.Path, pathErr.Err)
	}
	var invalid *project.InvalidError
	if permissionDenied && errors.As(err, &invalid) {
		return fmt.Sprintf("can't write in %s (permission denied)", invalid.Path)
	}
	var conflict *project.ConflictError
	if errors.As(err, &conflict) {
		return fmt.Sprintf("two Teamup setups apply here: %s and %s. Remove the one you don't use", conflict.FirstPath, conflict.SecondPath)
	}
	return strings.TrimPrefix(err.Error(), "project: ")
}

func setupChild(args ...string) error {
	_, err := setupChildOutput(args...)
	return err
}

func setupChildOutput(args ...string) (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return setupCommandOutput(exec.Command(executable, args...), (*exec.Cmd).Run)
}

func setupCoreChildOutput(args ...string) (string, error) {
	executable, err := prepareCore()
	if err != nil {
		return "", err
	}
	_ = os.Unsetenv(installerCurrentFolder)
	var stdout, stderr bytes.Buffer
	command, err := prepareOperatorCommand(executable, args, nil, &stdout, &stderr)
	if err != nil {
		return "", err
	}
	if command.start != nil {
		if err := command.start.run(&stdout, &stderr); err != nil {
			if detail := strings.TrimSpace(stderr.String()); detail != "" {
				return "", errors.New(detail)
			}
			return "", err
		}
		return stdout.String(), nil
	}
	return setupCommandOutput(exec.Command(executable, command.args...), runCoreCommand)
}

func setupCommandOutput(cmd *exec.Cmd, run func(*exec.Cmd) error) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := run(cmd); err != nil {
		for _, detail := range []string{stderr.String(), stdout.String()} {
			if detail = strings.TrimSpace(detail); detail != "" {
				return "", errors.New(detail)
			}
		}
		return "", err
	}
	return stdout.String(), nil
}
