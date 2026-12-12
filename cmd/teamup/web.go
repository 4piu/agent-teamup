package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	"github.com/4piu/agent-teamup/internal/project"
)

const (
	webStartUsage  = "teamup web start [--listen HOST:PORT] [--public-url URL]"
	webStopUsage   = "teamup web stop"
	webStatusUsage = "teamup web status [--json]"

	webWait          = 15 * time.Second
	webPoll          = 50 * time.Millisecond
	webStarting      = "The web page server is already running; its address is not available yet."
	webStopTimeout   = "Couldn't stop the web page server: it didn't stop within 15 seconds."
	webNotInstalled  = "The Web UI isn't installed. Install it with: teamup install webui@latest"
	webStopped       = "Web page server stopped."
	webNotRunning    = "The web page server isn't running."
	webAddressChange = "The web page server is already running; stop it first to change its address."
)

type webInvocation struct {
	operation string
	arguments []string
	json      bool
}

func parseWebCommand(args []string) (webInvocation, error) {
	if len(args) == 0 {
		return webInvocation{}, errors.New("usage: teamup web start | stop | status [--json]")
	}
	selections := webInvocation{operation: args[0]}
	switch args[0] {
	case "start":
		var err error
		selections.arguments, err = cli.ParseWebUIArguments(args[1:], "web start")
		if err != nil {
			return webInvocation{}, err
		}
	case "stop":
		if len(args) != 1 {
			return webInvocation{}, errors.New("usage: " + webStopUsage)
		}
	case "status":
		selections.json = len(args) == 2 && args[1] == "--json"
		if len(args) != 1 && !selections.json {
			return webInvocation{}, errors.New("usage: " + webStatusUsage)
		}
	default:
		return webInvocation{}, unknownCommandError{name: "web " + args[0]}
	}
	return selections, nil
}

func runWebCommand(args []string, stdout, stderr io.Writer) int {
	selections, err := parseWebCommand(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	selected, err := currentProject()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ctx, timeout := context.WithTimeout(ctx, webWait)
	defer timeout()
	switch selections.operation {
	case "status":
		err = writeWebStatus(stdout, selected, selections.json)
	case "stop":
		err = stopWebServer(ctx, stdout, selected)
	case "start":
		err = startWebServer(ctx, stdout, selected, selections.arguments)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func writeWebStatus(output io.Writer, selected project.Project, jsonOutput bool) error {
	held, status, err := webserver.Inspect(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return err
	}
	state := "stopped"
	switch {
	case status != nil:
		state = "running"
	case held:
		state = "starting"
	}
	if jsonOutput {
		document := struct {
			State   string             `json:"state"`
			Address string             `json:"address,omitempty"`
			Listen  string             `json:"listen,omitempty"`
			Pairing *webserver.Pairing `json:"pairing,omitempty"`
		}{State: state}
		if status != nil {
			pairing := status.Pairing
			pairing.Code = formattedWebCode(pairing.Code)
			pairing.Until = pairing.Until.UTC()
			document.Address, document.Listen, document.Pairing = status.Address, status.Listen, &pairing
		}
		return json.NewEncoder(output).Encode(document)
	}
	fmt.Fprintln(output, "Web page server: "+state)
	if status != nil {
		writeWebAddress(output, status)
	}
	return nil
}

func formattedWebCode(code string) string {
	if len(code) == 8 {
		return code[:4] + "-" + code[4:]
	}
	return ""
}

func writeWebAddress(output io.Writer, status *webserver.Document) {
	fmt.Fprintf(output, "Address: %s\n", status.Address)
	until := status.Pairing.Until.Local().Format("15:04:05")
	switch status.Pairing.State {
	case "code":
		fmt.Fprintf(output, "Pairing code: %s (until %s)\n", formattedWebCode(status.Pairing.Code), until)
	case "locked", "unavailable":
		fmt.Fprintf(output, "Pairing: %s until %s\n", status.Pairing.State, until)
	}
}

// awaitWebAddress waits only if another server already has the lock.
func awaitWebAddress(ctx context.Context, selected project.Project) (*webserver.Document, error) {
	ticker := time.NewTicker(webPoll)
	defer ticker.Stop()
	for {
		held, status, err := webserver.Inspect(selected.Root, selected.Binding.ProjectID)
		if err != nil || !held || status != nil {
			return status, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.New(webStarting)
		case <-ticker.C:
		}
	}
}

func stopWebServer(ctx context.Context, output io.Writer, selected project.Project) error {
	ticker := time.NewTicker(webPoll)
	defer ticker.Stop()
	var requested webserver.Generation
	for {
		held, status, err := webserver.Inspect(selected.Root, selected.Binding.ProjectID)
		if err != nil {
			return err
		}
		switch {
		case !held, requested.PID != 0 && status != nil && !requested.Equal(status.Generation()):
			message := webNotRunning
			if requested.PID != 0 {
				message = webStopped
			}
			fmt.Fprintln(output, message)
			return nil
		case requested.PID == 0 && status != nil:
			if err := webserver.RequestStop(webserver.DataDirectory(selected.Root), status.Generation()); err != nil {
				return fmt.Errorf("Couldn't stop the web page server: %w", err)
			}
			requested = status.Generation()
		}
		select {
		case <-ctx.Done():
			return errors.New(webStopTimeout)
		case <-ticker.C:
		}
	}
}

func startWebServer(ctx context.Context, output io.Writer, selected project.Project, args []string) error {
	status, err := awaitWebAddress(ctx, selected)
	if err != nil {
		return err
	}
	if status != nil {
		return fmt.Errorf("The web page server is already running at %s.", status.Address)
	}
	registry, err := plugins.NewProjectRegistry(selected.Root, plugins.NewProjectReferenceChecker(selected.Root, selected.Binding.ProjectID))
	if errors.Is(err, os.ErrNotExist) {
		return errors.New(webNotInstalled)
	}
	if err != nil {
		return err
	}
	if _, err := registry.Get(ctx, "teamup.webui"); errors.Is(err, plugins.ErrRegistrationNotFound) {
		return errors.New(webNotInstalled)
	} else if err != nil {
		return err
	}
	room, err := ensureWebRoom(ctx, selected.Root)
	if err != nil {
		return err
	}
	if room.ProjectID != selected.Binding.ProjectID || room.SocketPath == "" {
		return errors.New("runtime identity does not match the discovered project")
	}
	if runtime.GOOS == "windows" {
		if _, err := localruntime.PrepareProjectLocks(selected.Root, room.ProjectID); err != nil {
			return err
		}
	}
	log := webserver.ObserveLog(selected.Root)
	client, err := plugins.StartDetachedWebUI(ctx, registry, plugins.ClientLaunchContext{
		ProjectID: room.ProjectID, ProjectRoot: selected.Root, SocketPath: room.SocketPath, Arguments: args,
	})
	if err != nil {
		return webStartupFailure(log, err)
	}
	ticker := time.NewTicker(webPoll)
	defer ticker.Stop()
	for {
		_, status, err := webserver.Inspect(selected.Root, selected.Binding.ProjectID)
		if err != nil {
			return errors.Join(err, client.Abort())
		}
		if status != nil && status.PID == client.PID() {
			fmt.Fprintln(output, "Web page server started.")
			writeWebAddress(output, status)
			if client.JobBound() {
				fmt.Fprintln(output, "It stops when the program that started this command ends, because Windows keeps them together here.")
			}
			explicitListen, publicScheme := webAccessOptions(args, selected.Root, status)
			for _, line := range webserver.AccessLines(status.Listen, explicitListen, publicScheme) {
				fmt.Fprintln(output, line)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			abortErr := client.Abort()
			line := log.LastLine()
			if line == "" {
				line = "no output in its log"
			}
			return errors.Join(fmt.Errorf("The web page server didn't start: %s", line), abortErr)
		case <-client.Done():
			if other, err := awaitWebAddress(ctx, selected); err != nil {
				return err
			} else if other != nil {
				return fmt.Errorf("The web page server is already running at %s.", other.Address)
			}
			return webStartupFailure(log, errors.New("the server exited before reporting its address"))
		case <-ticker.C:
		}
	}
}

type webRoomEndpoint struct {
	ProjectID  string `json:"project_id"`
	SocketPath string `json:"socket_path"`
}

func ensureWebRoom(ctx context.Context, root string) (webRoomEndpoint, error) {
	core, err := prepareCore()
	if err != nil {
		return webRoomEndpoint{}, err
	}
	command := exec.CommandContext(ctx, core, "server", "ensure", "--json")
	command.Dir = root
	raw, err := command.Output()
	if err != nil {
		var exited *exec.ExitError
		if errors.As(err, &exited) && len(bytes.TrimSpace(exited.Stderr)) > 0 {
			return webRoomEndpoint{}, errors.New(string(bytes.TrimSpace(exited.Stderr)))
		}
		return webRoomEndpoint{}, err
	}
	var endpoint webRoomEndpoint
	err = json.Unmarshal(raw, &endpoint)
	return endpoint, err
}

func webStartupFailure(log webserver.LogObservation, fallback error) error {
	if lastLine := log.LastLine(); lastLine != "" {
		return errors.New(lastLine)
	}
	return fmt.Errorf("The web page server didn't start: %w", fallback)
}

func webAccessOptions(args []string, root string, status *webserver.Document) (explicitListen bool, publicScheme string) {
	for index := 0; index < len(args); index += 2 {
		switch args[index] {
		case "--listen":
			explicitListen = true
		case "--public-url":
			address, _ := url.Parse(args[index+1])
			publicScheme = address.Scheme
		}
	}
	if publicScheme != "" {
		return explicitListen, publicScheme
	}
	if status.Address != "http://"+webserver.DirectHost(status.Listen, explicitListen)+"/" {
		address, _ := url.Parse(status.Address)
		return explicitListen, address.Scheme
	}
	// An HTTP proxy address can be identical to the listener's direct URL.
	data, err := configprovider.ReadPluginSettings(filepath.Join(root, ".teamup", "config"), "teamup.webui")
	if err == nil {
		var settings struct {
			PublicURL string `json:"public_url"`
		}
		if json.Unmarshal(data, &settings) == nil {
			saved, err := url.Parse(settings.PublicURL)
			if err == nil && saved.String() == status.Address {
				return explicitListen, saved.Scheme
			}
		}
	}
	return explicitListen, ""
}

func openRunningWebUI(ctx context.Context, output io.Writer, selected project.Project, options bool, opener func(context.Context, string) error) (bool, error) {
	status, err := awaitWebAddress(ctx, selected)
	if err != nil || status == nil {
		return false, err
	}
	if options {
		return true, errors.New(webAddressChange)
	}
	if err := opener(ctx, status.Address); err != nil {
		fmt.Fprintf(output, "Couldn't open a browser here. Open %s yourself.\n", status.Address)
	} else {
		fmt.Fprintf(output, "Opened %s in your browser.\n", status.Address)
	}
	return true, nil
}

func runWebOpen(args []string) error {
	if _, err := cli.ParseWebUIArguments(args[1:], "open"); err != nil {
		return usageError(err.Error())
	}
	selected, err := currentProject()
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), webWait)
		defer cancel()
		opener := func(ctx context.Context, target string) error {
			if os.Getenv("TEAMUP_WEBUI_NO_BROWSER") == "1" {
				return errors.New("browser opening disabled")
			}
			return webserver.OpenBrowser(ctx, target)
		}
		handled, err := openRunningWebUI(ctx, os.Stdout, selected, len(args) > 1, opener)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return childExit(1)
		}
		if handled {
			return nil
		}
	}
	return dispatch(args)
}
