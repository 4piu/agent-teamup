package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/config"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/store"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

type fakeState struct{ cursor int64 }

func (state fakeState) LoadSyncState(context.Context) (store.SyncState, error) {
	return store.SyncState{DurableCursor: state.cursor}, nil
}

type fakeTeamup struct {
	mu         sync.Mutex
	health     []bool
	healthSeen chan bool
	streamMode string
	cursor     int64
}

func (fake *fakeTeamup) PublishHealth(_ context.Context, ready bool) error {
	fake.mu.Lock()
	fake.health = append(fake.health, ready)
	fake.mu.Unlock()
	select {
	case fake.healthSeen <- ready:
	default:
	}
	return nil
}

func (*fakeTeamup) GetSnapshot(context.Context) (teamup.Snapshot, error) {
	return teamup.Snapshot{}, nil
}

func (fake *fakeTeamup) StreamEvents(ctx context.Context, cursor int64, consume func(context.Context, teamup.Event) error) error {
	fake.cursor = cursor
	if fake.streamMode == "nil" {
		return nil
	}
	if fake.streamMode == "error" {
		return errors.New("stream failed")
	}
	if err := consume(ctx, teamup.Event{Type: "live.snapshot", Data: []byte(`{}`)}); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func (fake *fakeTeamup) Health() []bool {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return append([]bool(nil), fake.health...)
}

func serviceOptions() Options {
	return Options{
		HeartbeatInterval: time.Second,
		Configuration:     config.Document{FormatVersion: 1, DiscordGuildID: "1", DiscordChannelID: "2", DiscordOwnerUserID: "3", BotTokenPath: "/token", StateDirectory: "/state"},
		BotToken:          "secret", HandleDiscord: func(context.Context, discord.Event) error { return nil },
		HandleTeamup: func(context.Context, teamup.Event) error { return nil },
	}
}

func validFakeDiscord() *discord.Fake {
	return &discord.Fake{IdentityDoc: discord.Identity{ApplicationID: "4", GuildID: "1", ChannelID: "2", OwnerUserID: "3", CanViewChannel: true, CanSendMessages: true}}
}

func TestRunReadinessCancellationAndIndependentHealth(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	core := &fakeTeamup{healthSeen: make(chan bool, 8)}
	provider := validFakeDiscord()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, core, fakeState{cursor: 9}, provider, serviceOptions()) }()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ready := <-core.healthSeen:
			if ready {
				cancel()
				goto stopped
			}
		case <-deadline:
			t.Fatal("service did not become ready")
		}
	}
stopped:
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if core.cursor != 9 || provider.CloseCount() != 1 {
		t.Fatalf("cursor=%d close=%d", core.cursor, provider.CloseCount())
	}
	health := core.Health()
	if len(health) < 3 || health[0] || !health[1] || health[len(health)-1] {
		t.Fatalf("health sequence = %v", health)
	}
	request := provider.OpenRequests()[0]
	if request.Intents != discord.GatewayIntentsNone || request.Token != "secret" {
		t.Fatalf("provider open = %#v", request)
	}
}

type immediateAdapter struct{ session discord.Session }

func (adapter immediateAdapter) Open(context.Context, discord.OpenRequest) (discord.Session, error) {
	return adapter.session, nil
}

type immediateSession struct {
	runErr error
	block  bool
}

func (immediateSession) Identity(context.Context) (discord.Identity, error) {
	return discord.Identity{ApplicationID: "4", GuildID: "1", ChannelID: "2", OwnerUserID: "3", CanViewChannel: true, CanSendMessages: true}, nil
}
func (session immediateSession) Run(ctx context.Context, ready func(), _ discord.EventHandler) error {
	ready()
	if session.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return session.runErr
}
func (immediateSession) DeferInteraction(context.Context, discord.InteractionRef) error { return nil }
func (immediateSession) RespondInteraction(context.Context, discord.InteractionRef, string) error {
	return nil
}
func (immediateSession) CompleteDeferredInteraction(context.Context, discord.InteractionRef, string) (string, error) {
	return "1", nil
}
func (immediateSession) SendChannelMessage(context.Context, discord.OutboundMessage) (string, error) {
	return "1", nil
}
func (immediateSession) Close() error { return nil }

func TestRunTreatsNilLoopExitAsFatal(t *testing.T) {
	for _, test := range []struct {
		name       string
		streamMode string
		runErr     error
		want       string
	}{
		{name: "discord", runErr: nil, want: "Discord event loop: loop exited"},
		{name: "teamup", streamMode: "nil", want: "Teamup event loop: loop exited"},
	} {
		t.Run(test.name, func(t *testing.T) {
			core := &fakeTeamup{healthSeen: make(chan bool, 8), streamMode: test.streamMode}
			adapter := immediateAdapter{session: immediateSession{runErr: test.runErr, block: test.name == "teamup"}}
			err := Run(context.Background(), core, fakeState{}, adapter, serviceOptions())
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestRunRejectsIdentityMismatchWithoutLeakingToken(t *testing.T) {
	core := &fakeTeamup{healthSeen: make(chan bool, 8)}
	provider := validFakeDiscord()
	provider.IdentityDoc.GuildID = "wrong"
	err := Run(context.Background(), core, fakeState{}, provider, serviceOptions())
	if err == nil || !strings.Contains(err.Error(), "scope does not match") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error = %v", err)
	}
	if health := core.Health(); len(health) != 2 || health[0] || health[1] {
		t.Fatalf("health = %v", health)
	}
}
