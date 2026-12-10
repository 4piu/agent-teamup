package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const setupUsage = "teamup setup [--from DIR | --core SOURCE] [--channel stable|dev] [--plugins LIST|none] [--connect LIST|none] [--yes]"

var setupConnectors = []string{"claude", "codex", "opencode", "copilot", "antigravity"}

var setupConnectorNames = map[string]string{
	"claude": "Claude Code", "codex": "Codex", "opencode": "OpenCode",
	"copilot": "Copilot", "antigravity": "Antigravity",
}

var setupPlugins = []struct {
	option, name, step, question string
}{
	{"webui", "webui", "Install Web UI", "Install the Web UI (the page you use in a browser)? [Y/n]"},
	{"agents", "session-manager", "Install Agent manager", "Install the Agent manager (starts and runs agents for you)? [Y/n]"},
}

type setupOptions struct {
	install             []string
	channel             string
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
		if i+1 == len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
			return options, invalid
		}
		i++
		value := args[i]
		switch flag {
		case "--from", "--core":
			if options.install != nil {
				return options, invalid
			}
			options.install = []string{"install", value}
			if flag == "--from" {
				options.install = []string{"install", "--from", value}
			}
		case "--channel":
			if value != toolchain.ChannelStable && value != toolchain.ChannelDev {
				return options, usageError("--channel must be stable or dev")
			}
			options.channel = value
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
		line, _ := input.ReadString('\n')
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

func (o *setupOptions) choose(input *bufio.Reader, out io.Writer, interactive bool, installedPlugins map[string]toolchain.Plugin, installedConnector, onPath func(string) bool) {
	ask := interactive && !o.yes
	if o.plugins == nil {
		for _, plugin := range setupPlugins {
			_, installed := installedPlugins["teamup."+plugin.name]
			if installed || !ask || askSetupQuestion(input, out, plugin.question, true) {
				o.plugins = append(o.plugins, plugin.option)
			}
		}
	}
	if o.connectors == nil {
		for _, id := range setupConnectors {
			if onPath(id) && (installedConnector(id) || !ask || askSetupQuestion(input, out, "Connect "+setupConnectorNames[id]+"? [Y/n]", true)) {
				o.connectors = append(o.connectors, id)
			}
		}
	}
}

type setupFailure struct{ error }

func runSetup(args []string) error {
	return runSetupWithInput(args, bufio.NewReader(os.Stdin), noArgTerminal(os.Stdin, os.Stdout))
}

func runSetupWithInput(args []string, input *bufio.Reader, interactive bool) error {
	options, err := parseSetup(args)
	if err != nil {
		return err
	}

	ctx := context.Background()
	selected, projectErr := currentProject()
	initialized := projectErr == nil
	out := os.Stdout
	if !initialized && !isNoProject(projectErr) {
		return printSetupResult(out, "Set up this folder", false, projectErr)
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
	options.choose(input, out, interactive, doc.Plugins, connectorInstalled, func(id string) bool {
		if id == "antigravity" {
			id = "agy"
		}
		_, err := exec.LookPath(id)
		return err == nil
	})

	if !initialized {
		selected, projectErr = project.Init(ctx, ".")
	}
	if err := printSetupResult(out, "Set up this folder", initialized, projectErr); err != nil {
		return err
	}

	installed := toolchain.VerifyCore(selected.Root, corePath(selected.Root)) == nil
	err = setupCore(selected, options, installed, pinErr)
	if err := printSetupResult(out, "Install Teamup", installed, err); err != nil {
		return err
	}

	for _, plugin := range setupPlugins {
		_, installed := doc.Plugins["teamup."+plugin.name]
		chosen := slices.Contains(options.plugins, plugin.option)
		if err := runSetupPlugin(out, plugin.step, plugin.name, installed, chosen, setupChild); err != nil {
			return err
		}
	}

	if len(options.connectors) == 0 {
		fmt.Fprintln(out, "– Connect coding tools (skipped)")
	} else {
		if launcherErr != nil {
			return printSetupResult(out, "Connect coding tools", false, launcherErr)
		}
		connected := true
		for _, connector := range options.connectors {
			if connectorInstalled(connector) {
				continue
			}
			connected = false
			if err = setupChild("connector", connector, "install"); err != nil {
				err = fmt.Errorf("%s: %w", connector, err)
				break
			}
		}
		if err := printSetupResult(out, "Connect coding tools", connected, err); err != nil {
			return err
		}
	}

	_, state, _ := runtimecore.InspectPassive(ctx, selected.Root)
	if state != runtimecore.PassiveServerRunning {
		err = setupChild("start")
	}
	if err := printSetupResult(out, "Start the room", state == runtimecore.PassiveServerRunning, err); err != nil {
		return err
	}
	fmt.Fprintln(out, cli.RoomRunningLine(selected.Root))
	return nil
}

func setupCore(selected project.Project, options setupOptions, installed bool, pinErr error) error {
	if pinErr != nil && !errors.Is(pinErr, os.ErrNotExist) {
		return pinErr
	}
	recordChannel := func() error {
		return toolchain.Update(selected.Root, func(doc *toolchain.Document) error {
			doc.Channel = options.channel
			return nil
		})
	}
	if options.channel != "" && pinErr == nil {
		if err := recordChannel(); err != nil {
			return err
		}
	}
	if installed {
		return nil
	}
	if options.install == nil {
		options.install = []string{"install", "core@latest"}
	}
	if options.channel == "" || pinErr == nil {
		return setupChild(options.install...)
	}

	if err := installFirstSetupCore(options); err != nil {
		return err
	}
	return recordChannel()
}

func installFirstSetupCore(options setupOptions) error {
	if len(options.install) != 2 {
		return setupChild(options.install...)
	}
	source := options.install[1]
	if strings.Contains(source, "://") || !strings.Contains(source, "@") || strings.ContainsRune(source, os.PathSeparator) {
		return setupChild(options.install...)
	}
	if _, err := os.Lstat(source); err == nil {
		return setupChild(options.install...)
	}
	savedOut, savedReport := installOut, installReport
	installOut, installReport = io.Discard, io.Discard
	defer func() { installOut, installReport = savedOut, savedReport }()
	return installWithChannel(options.install[1:], options.channel)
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
		fmt.Fprintf(out, "✗ %s: %s\n", step, strings.Join(strings.Fields(err.Error()), " "))
		return setupFailure{err}
	case alreadyDone:
		fmt.Fprintf(out, "– %s (already done)\n", step)
	default:
		fmt.Fprintf(out, "✓ %s\n", step)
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
