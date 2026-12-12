package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	webui "github.com/4piu/agent-teamup/plugins/webui"
)

func main() { os.Exit(run()) }

func run() int {
	arguments, err := parseArguments(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	ctx, stopParentWatch, err := notifyParentExit(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer stopParentWatch()
	bootstrap, err := webui.ReadInheritedClientBootstrap()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var output, diagnostics io.Writer = os.Stdout, os.Stderr
	terminal := isTerminal(os.Stdout)
	background := os.Getenv("TEAMUP_WEBUI_BACKGROUND") == "1"
	if background {
		logPath := webserver.LogPath(bootstrap.ProjectRoot)
		writer := logrotate.New(logPath, func() logrotate.Policy {
			settings := configprovider.SavedSettings(bootstrap.ProjectRoot)
			return logrotate.Policy{MaxBytes: settings.LogMaxBytes, Keep: int(settings.LogKeep)}
		}, os.Stderr)
		writer.RedirectStderr()
		defer writer.Close()
		log.SetOutput(writer)
		output, diagnostics, terminal = writer, writer, false
	}
	options := webui.Options{Output: output, Terminal: terminal, Background: background, Listen: arguments.listen, PublicURL: arguments.publicURL,
		Wake: webui.ProjectServerWaker(bootstrap.ProjectRoot)}
	if err := webui.Run(ctx, bootstrap, options); err != nil {
		fmt.Fprintln(diagnostics, err)
		return 1
	}
	return 0
}

type arguments struct{ listen, publicURL string }

// parseArguments accepts an optional --listen HOST:PORT and an optional
// --public-url URL, each at most once, as "--flag value" or "--flag=value".
// The Web UI validates both values when it starts.
func parseArguments(args []string) (arguments, error) {
	usage := errors.New("usage: teamup-webui [--listen HOST:PORT] [--public-url URL]")
	var result arguments
	seen := map[string]bool{}
	for index := 0; index < len(args); index++ {
		name, value, inline := strings.Cut(args[index], "=")
		if !inline {
			if index+1 >= len(args) {
				return arguments{}, usage
			}
			index++
			value = args[index]
		}
		if value == "" || seen[name] {
			return arguments{}, usage
		}
		seen[name] = true
		switch name {
		case "--listen":
			result.listen = value
		case "--public-url":
			result.publicURL = value
		default:
			return arguments{}, usage
		}
	}
	return result, nil
}

// isTerminal reports whether file is a character device, so the pairing
// status can be one updated line rather than a line per change.
func isTerminal(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
