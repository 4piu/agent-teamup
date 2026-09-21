// Package service coordinates the bridge's independent health, Teamup event,
// and Discord Gateway lifecycles.
package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/config"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/store"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

type TeamupClient interface {
	PublishHealth(context.Context, bool) error
	GetSnapshot(context.Context) (teamup.Snapshot, error)
	StreamEvents(context.Context, int64, func(context.Context, teamup.Event) error) error
}

type State interface {
	LoadSyncState(context.Context) (store.SyncState, error)
}

type Options struct {
	HeartbeatInterval time.Duration
	Configuration     config.Document
	BotToken          string
	HandleDiscord     discord.EventHandler
	HandleTeamup      func(context.Context, teamup.Event) error
}

func Run(ctx context.Context, client TeamupClient, state State, adapter discord.Adapter, options Options) (returnErr error) {
	if client == nil || state == nil || adapter == nil || options.HandleDiscord == nil || options.HandleTeamup == nil {
		return errors.New("Teamup client, state, Discord adapter, and event handlers are required")
	}
	if options.HeartbeatInterval < 100*time.Millisecond || options.HeartbeatInterval > 5*time.Minute {
		return errors.New("heartbeat interval is outside the supported bound")
	}
	if options.BotToken == "" {
		return errors.New("Discord bot token is required")
	}
	if err := options.Configuration.Validate(); err != nil {
		return err
	}
	if err := client.PublishHealth(ctx, false); err != nil {
		return fmt.Errorf("publish initial bridge health: %w", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var ready atomic.Bool
	var healthMu sync.Mutex
	loopErrors := make(chan error, 3)
	go heartbeat(runCtx, client, &ready, &healthMu, options.HeartbeatInterval, loopErrors)
	defer func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutdownCancel()
		ready.Store(false)
		healthMu.Lock()
		err := client.PublishHealth(shutdownCtx, false)
		healthMu.Unlock()
		if err != nil && returnErr == nil && ctx.Err() == nil {
			returnErr = fmt.Errorf("publish final bridge health: %w", err)
		}
	}()

	request := discord.OpenRequest{
		Token: options.BotToken, GuildID: options.Configuration.DiscordGuildID,
		ChannelID: options.Configuration.DiscordChannelID, OwnerUserID: options.Configuration.DiscordOwnerUserID,
		Intents: discord.GatewayIntentsNone,
	}
	session, err := adapter.Open(runCtx, request)
	if err != nil {
		return errors.New("open Discord Gateway session")
	}
	defer session.Close()
	identity, err := session.Identity(runCtx)
	if err != nil {
		return errors.New("validate Discord application and channel")
	}
	if err := discord.ValidateIdentity(identity, request); err != nil {
		return err
	}
	if _, err := client.GetSnapshot(runCtx); err != nil {
		return fmt.Errorf("read Teamup snapshot: %w", err)
	}
	recovery, err := state.LoadSyncState(runCtx)
	if err != nil {
		return fmt.Errorf("read bridge recovery state: %w", err)
	}

	discordStarted := make(chan struct{}, 1)
	go func() {
		err := session.Run(runCtx, func() { discordStarted <- struct{}{} }, options.HandleDiscord)
		if runCtx.Err() == nil {
			if err == nil {
				err = errors.New("loop exited without cancellation")
			}
			loopErrors <- fmt.Errorf("Discord event loop: %w", err)
		}
	}()
	streamStarted := make(chan struct{}, 1)
	go func() {
		first := true
		err := client.StreamEvents(runCtx, recovery.DurableCursor, func(eventCtx context.Context, event teamup.Event) error {
			err := options.HandleTeamup(eventCtx, event)
			if first && err == nil {
				first = false
				streamStarted <- struct{}{}
			}
			return err
		})
		if runCtx.Err() == nil {
			if err == nil {
				err = errors.New("loop exited without cancellation")
			}
			loopErrors <- fmt.Errorf("Teamup event loop: %w", err)
		}
	}()

	for discordStarted != nil || streamStarted != nil {
		select {
		case <-ctx.Done():
			return nil
		case err := <-loopErrors:
			return err
		case <-discordStarted:
			discordStarted = nil
		case <-streamStarted:
			streamStarted = nil
		}
	}
	healthMu.Lock()
	ready.Store(true)
	err = client.PublishHealth(ctx, true)
	if err != nil {
		ready.Store(false)
	}
	healthMu.Unlock()
	if err != nil {
		return fmt.Errorf("publish ready bridge health: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-loopErrors:
		return err
	}
}

func heartbeat(ctx context.Context, client TeamupClient, ready *atomic.Bool, healthMu *sync.Mutex, interval time.Duration, failures chan<- error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			healthMu.Lock()
			err := client.PublishHealth(ctx, ready.Load())
			healthMu.Unlock()
			if err != nil && ctx.Err() == nil {
				select {
				case failures <- fmt.Errorf("publish bridge heartbeat: %w", err):
				default:
				}
				return
			}
		}
	}
}
