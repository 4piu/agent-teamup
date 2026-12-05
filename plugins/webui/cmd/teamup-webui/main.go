package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	webui "github.com/4piu/agent-teamup/plugins/webui"
)

func main() {
	arguments, err := parseArguments(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ctx, stopParentWatch, err := notifyParentExit(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer stopParentWatch()
	bootstrap, err := webui.ReadInheritedClientBootstrap()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	options := webui.Options{Output: os.Stdout, Terminal: isTerminal(os.Stdout), Listen: arguments.listen, PublicURL: arguments.publicURL,
		Wake: webui.ProjectServerWaker(bootstrap.ProjectRoot)}
	if err := webui.Run(ctx, bootstrap, options); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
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
