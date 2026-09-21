package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/config"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/service"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/store"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, unavailableAdapter{}); err != nil && ctx.Err() == nil {
		_, _ = fmt.Fprintln(os.Stderr, "teamup-discord-bridge: service unavailable")
		os.Exit(1)
	}
}

// unavailableAdapter keeps the process fail-closed until checkpoint 5 wires
// real command and forwarding handlers to the exercised production transport.
type unavailableAdapter struct{}

func (unavailableAdapter) Open(context.Context, discord.OpenRequest) (discord.Session, error) {
	return nil, errors.New("production Discord behavior is not implemented")
}

func run(ctx context.Context, adapter discord.Adapter) error {
	bootstrap, err := teamup.ReadBootstrap()
	if err != nil {
		return err
	}
	document, err := config.Load(bootstrap.ConfigPath)
	if err != nil {
		return err
	}
	token, err := config.ReadBotToken(document.BotTokenPath)
	if err != nil {
		return err
	}
	state, err := store.Open(ctx, document.StateDirectory, bootstrap.ProjectID)
	if err != nil {
		return err
	}
	defer state.Close()
	client, err := teamup.NewClient(bootstrap)
	if err != nil {
		return err
	}
	defer client.Close()
	return service.Run(ctx, client, state, adapter, service.Options{
		HeartbeatInterval: time.Duration(bootstrap.HeartbeatIntervalMS) * time.Millisecond,
		Configuration:     document, BotToken: token,
		HandleDiscord: func(context.Context, discord.Event) error { return nil },
		HandleTeamup:  func(context.Context, teamup.Event) error { return nil },
	})
}
