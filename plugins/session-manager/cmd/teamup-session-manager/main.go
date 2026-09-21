package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codexproxy"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.Getenv, os.Getwd))
}

type environment func(string) string
type workingDirectory func() (string, error)

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, getenv environment, getwd workingDirectory) int {
	if len(args) == 0 || args[0] != "proxy" {
		_, _ = io.WriteString(stderr, "teamup-session-manager: service bootstrap is required\n")
		return 2
	}
	if len(args) != 5 || args[1] != "--teamup-bin" || args[3] != "--codex-bin" {
		_, _ = io.WriteString(stderr, "teamup-session-manager: invalid proxy launch\n")
		return 2
	}
	if getenv == nil || getwd == nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: proxy environment is unavailable\n")
		return 1
	}
	directory, err := getwd()
	if err != nil {
		_, _ = io.WriteString(stderr, "teamup-session-manager: proxy working directory is unavailable\n")
		return 1
	}
	for _, value := range []string{args[2], args[4], directory} {
		if !filepath.IsAbs(value) || filepath.Clean(value) != value {
			_, _ = io.WriteString(stderr, "teamup-session-manager: proxy paths are invalid\n")
			return 1
		}
	}
	options := codexproxy.Options{
		ConnectorExecutable: args[2],
		ConnectorArgs:       []string{"connector", "codex", "mcp", "--codex-bin", args[4]},
		Directory:           directory,
		Environment:         os.Environ(),
		BindingID:           getenv(codexproxy.BindingEnvironment),
		EvidenceSocket:      getenv(codexproxy.LifecycleEnvironment),
	}
	if err = codexproxy.Run(ctx, stdin, stdout, options); err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			_, _ = fmt.Fprintln(stderr, "teamup-session-manager: connector proxy stopped")
		}
		return 1
	}
	return 0
}
