package main

import (
	"context"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/hostservice"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "teamup-session-manager: unsupported mode")
		os.Exit(2)
	}
	if err := runService(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "teamup-session-manager: service stopped: %v\n", err)
		os.Exit(1)
	}
}
func runService(ctx context.Context) error {
	b, err := teamup.ReadBootstrap()
	if err != nil {
		return err
	}
	client, err := teamup.NewClient(b)
	if err != nil {
		return err
	}
	defer client.Close()
	return hostservice.Run(ctx, b, client)
}
