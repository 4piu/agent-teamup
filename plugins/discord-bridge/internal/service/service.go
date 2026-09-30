// Package service composes the Teamup core, durable bridge journals, and the
// provider-neutral Discord transport into one bounded bridge controller.
package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/commands"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/config"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/store"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

const (
	defaultInteractionWorkers = 4
	maximumInteractionWorkers = 32
	defaultInteractionTimeout = 45 * time.Second
	defaultReconnectInitial   = 100 * time.Millisecond
	defaultReconnectMaximum   = 5 * time.Second
	maximumAcknowledgedIDs    = 4096
	acknowledgedIDLifetime    = 16 * time.Minute
)

type TeamupClient interface {
	PublishHealth(context.Context, bool) error
	GetSnapshot(context.Context) (teamup.Snapshot, error)
	GetMessage(context.Context, string) (teamup.Message, error)
	ListMessages(context.Context, url.Values) (teamup.MessagePage, error)
	ListDeliveries(context.Context, url.Values) (teamup.DeliveryPage, error)
	SendBridgeMessageJSON(context.Context, string, []byte) (teamup.MessageAdmission, error)
	StreamEvents(context.Context, int64, func(context.Context, teamup.Event) error) error
}

type State interface {
	LoadSyncState(context.Context) (store.SyncState, error)
	SaveSyncState(context.Context, int64, int64) error
	ClaimInteraction(context.Context, store.InteractionInput) (store.InteractionRecord, bool, error)
	GetInteraction(context.Context, string) (store.InteractionRecord, error)
	ListPendingInteractions(context.Context, int) ([]store.InteractionRecord, error)
	RequeueInteraction(context.Context, string, string) error
	CompleteInteraction(context.Context, string, string, store.InteractionState, string, string, string) error
	EnsureOutbound(context.Context, store.OutboundInput) (store.OutboundRecord, bool, error)
	ClaimOutbound(context.Context, string) (store.OutboundRecord, bool, error)
	CompleteOutbound(context.Context, string, store.OutboundState, string, string) error
	ListPendingOutbounds(context.Context, int) ([]store.OutboundRecord, error)
	PrepareChannelDelete(context.Context, string, int64) error
	ReleaseChannelDelete(context.Context, string) error
	PurgeDeletedChannel(context.Context, string) error
	ChannelDeleteIntents(context.Context) ([]string, error)
}

type Options struct {
	HeartbeatInterval     time.Duration
	Configuration         config.Document
	BotToken              string
	MaxInteractionWorkers int
	InteractionTimeout    time.Duration
	ReconnectInitial      time.Duration
	ReconnectMaximum      time.Duration
	ControlSocketPath     string
}

type controller struct {
	client  TeamupClient
	state   State
	session discord.Session
	options Options
	scope   commands.Scope
	runCtx  context.Context

	cacheMu  sync.RWMutex
	snapshot teamup.Snapshot
	room     commands.Room
	human    commands.Member

	syncMu           sync.Mutex
	durableCursor    int64
	messageWatermark int64
	outboundMu       sync.Mutex
	deleteMu         sync.Mutex
	deleteGuardID    string
	deleteChannelID  string

	activeMu           sync.Mutex
	activeInteractions map[string]struct{}
	acknowledgedIDs    map[string]time.Time
	acknowledgedOrder  []acknowledgedID
	interactionSlots   chan struct{}
	workers            sync.WaitGroup
	acceptMu           sync.Mutex
	closing            bool
	loops              sync.WaitGroup

	healthMu              sync.Mutex
	ready                 atomic.Bool
	recoveryDone          atomic.Bool
	discordReady          atomic.Bool
	streamReady           atomic.Bool
	deleteRecoveryPending atomic.Bool
	readyOnce             sync.Once
	readySignal           chan struct{}
	failures              chan error
}

func Run(ctx context.Context, client TeamupClient, state State, adapter discord.Adapter, options Options) (returnErr error) {
	options = withDefaults(options)
	if client == nil || state == nil || adapter == nil {
		return errors.New("Teamup client, state, and Discord adapter are required")
	}
	if options.HeartbeatInterval < 100*time.Millisecond || options.HeartbeatInterval > 5*time.Minute {
		return errors.New("heartbeat interval is outside the supported bound")
	}
	if options.MaxInteractionWorkers < 1 || options.MaxInteractionWorkers > maximumInteractionWorkers ||
		options.InteractionTimeout < time.Second || options.InteractionTimeout > 10*time.Minute ||
		options.ReconnectInitial < 10*time.Millisecond || options.ReconnectMaximum < options.ReconnectInitial || options.ReconnectMaximum > time.Minute {
		return errors.New("bridge controller bounds are invalid")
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
	control := &controller{
		client: client, state: state, options: options,
		runCtx:             runCtx,
		activeInteractions: make(map[string]struct{}),
		acknowledgedIDs:    make(map[string]time.Time),
		interactionSlots:   make(chan struct{}, options.MaxInteractionWorkers),
		readySignal:        make(chan struct{}), failures: make(chan error, 4),
	}
	defer func() {
		cancel()
		control.acceptMu.Lock()
		control.closing = true
		control.acceptMu.Unlock()
		control.loops.Wait()
		control.workers.Wait()
		if control.session != nil {
			_ = control.session.Close()
		}
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutdownCancel()
		control.healthMu.Lock()
		control.ready.Store(false)
		err := client.PublishHealth(shutdownCtx, false)
		control.healthMu.Unlock()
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
	control.session = session
	identity, err := session.Identity(runCtx)
	if err != nil {
		return errors.New("validate Discord application and channel")
	}
	if err := discord.ValidateIdentity(identity, request); err != nil {
		return err
	}
	control.scope = commands.Scope{ApplicationID: identity.ApplicationID, GuildID: identity.GuildID, ChannelID: identity.ChannelID, OwnerUserID: identity.OwnerUserID}

	snapshot, err := client.GetSnapshot(runCtx)
	if err != nil {
		return fmt.Errorf("read Teamup snapshot: %w", err)
	}
	if err := control.replaceSnapshot(snapshot); err != nil {
		return err
	}
	if err := control.reconcileDeletedChannels(runCtx, snapshot); err != nil {
		return fmt.Errorf("reconcile deleted channel journal: %w", err)
	}
	recovery, err := state.LoadSyncState(runCtx)
	if err != nil {
		return fmt.Errorf("read bridge recovery state: %w", err)
	}
	if recovery.DurableCursor > snapshot.ThroughSequence {
		return errors.New("bridge durable cursor is beyond the Teamup snapshot")
	}
	control.durableCursor, control.messageWatermark = recovery.DurableCursor, recovery.MessageWatermark
	if err := control.recoverPendingInteractions(runCtx); err != nil {
		return fmt.Errorf("recover pending Teamup input: %w", err)
	}
	if err := control.recoverPendingOutbounds(runCtx); err != nil {
		return fmt.Errorf("recover pending Discord output: %w", err)
	}
	if err := control.recoverHistory(runCtx, snapshot); err != nil {
		return fmt.Errorf("recover Teamup message history: %w", err)
	}
	control.recoveryDone.Store(true)
	if options.ControlSocketPath != "" {
		if err := control.startDeleteControl(runCtx, options.ControlSocketPath); err != nil {
			return fmt.Errorf("start bridge delete control: %w", err)
		}
	}

	go heartbeat(runCtx, control)
	control.loops.Add(2)
	go func() {
		defer control.loops.Done()
		control.runDiscord(runCtx)
	}()
	go func() {
		defer control.loops.Done()
		control.runEvents(runCtx)
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-control.failures:
		return err
	case <-control.readySignal:
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-control.failures:
		return err
	}
}

func withDefaults(options Options) Options {
	if options.MaxInteractionWorkers == 0 {
		options.MaxInteractionWorkers = defaultInteractionWorkers
	}
	if options.InteractionTimeout == 0 {
		options.InteractionTimeout = defaultInteractionTimeout
	}
	if options.ReconnectInitial == 0 {
		options.ReconnectInitial = defaultReconnectInitial
	}
	if options.ReconnectMaximum == 0 {
		options.ReconnectMaximum = defaultReconnectMaximum
	}
	return options
}

func (control *controller) runDiscord(ctx context.Context) {
	err := control.session.Run(ctx, func(ready bool) {
		control.discordReady.Store(ready)
		control.refreshReady(ctx)
	}, control.handleDiscord)
	if ctx.Err() == nil {
		if err == nil {
			err = errors.New("loop exited without cancellation")
		}
		control.fail(fmt.Errorf("Discord event loop: %w", err))
	}
}

func heartbeat(ctx context.Context, control *controller) {
	ticker := time.NewTicker(control.options.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			control.healthMu.Lock()
			err := control.client.PublishHealth(ctx, control.ready.Load())
			control.healthMu.Unlock()
			if err != nil && ctx.Err() == nil {
				control.fail(fmt.Errorf("publish bridge heartbeat: %w", err))
				return
			}
		}
	}
}

func (control *controller) refreshReady(ctx context.Context) {
	control.healthMu.Lock()
	defer control.healthMu.Unlock()
	wanted := control.recoveryDone.Load() && control.discordReady.Load() && control.streamReady.Load() && !control.deleteRecoveryPending.Load()
	prior := control.ready.Load()
	if prior == wanted {
		return
	}
	control.ready.Store(wanted)
	err := control.client.PublishHealth(ctx, wanted)
	if err != nil {
		control.ready.Store(false)
		control.fail(fmt.Errorf("publish bridge readiness: %w", err))
		return
	}
	if wanted {
		control.readyOnce.Do(func() { close(control.readySignal) })
	}
}

func (control *controller) fail(err error) {
	if err == nil {
		return
	}
	select {
	case control.failures <- err:
	default:
	}
}

func (control *controller) replaceSnapshot(snapshot teamup.Snapshot) error {
	room, err := commands.RoomFromSnapshot(snapshot)
	if err != nil {
		return fmt.Errorf("validate Teamup room snapshot: %w", err)
	}
	human, err := activeHuman(room)
	if err != nil {
		return err
	}
	control.cacheMu.Lock()
	control.snapshot, control.room, control.human = snapshot, room, human
	control.cacheMu.Unlock()
	return nil
}

func activeHuman(room commands.Room) (commands.Member, error) {
	var found commands.Member
	count := 0
	for _, member := range room.Members {
		if member.Kind == "human" && member.Status == "active" {
			found, count = member, count+1
		}
	}
	if count != 1 {
		return commands.Member{}, errors.New("Teamup room must contain exactly one active human")
	}
	return found, nil
}

func (control *controller) cachedRoom() (teamup.Snapshot, commands.Room, commands.Member) {
	control.cacheMu.RLock()
	defer control.cacheMu.RUnlock()
	return control.snapshot, control.room, control.human
}
