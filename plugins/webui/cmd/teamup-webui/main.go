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
	listen, err := parseArguments(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	bootstrap, err := webui.ReadInheritedClientBootstrap()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := webui.Run(ctx, bootstrap, webui.Options{Output: os.Stdout, Listen: listen, Wake: webui.ProjectServerWaker(bootstrap.ProjectRoot)}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// parseArguments accepts only an optional --listen HOST:PORT.
func parseArguments(args []string) (string, error) {
	const usage = "usage: teamup-webui [--listen HOST:PORT]"
	switch {
	case len(args) == 0:
		return "", nil
	case len(args) == 1 && strings.HasPrefix(args[0], "--listen="):
		return nonEmpty(strings.TrimPrefix(args[0], "--listen="), usage)
	case len(args) == 2 && args[0] == "--listen":
		return nonEmpty(args[1], usage)
	default:
		return "", errors.New(usage)
	}
}

func nonEmpty(value, usage string) (string, error) {
	if value == "" {
		return "", errors.New(usage)
	}
	return value, nil
}
