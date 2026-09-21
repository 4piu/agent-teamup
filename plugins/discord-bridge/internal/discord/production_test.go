package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ddiscord "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type recordingProvider struct {
	profile          providerProfile
	profileErr       error
	registerErr      error
	openErr          error
	events           chan Event
	profileGuild     string
	profileChannel   string
	profileOwner     string
	registerApp      string
	registerGuild    string
	responses        []providerResponse
	updates          []providerMessage
	messages         []providerMessage
	interactionError error
	updateError      error
	messageError     error
	closed           int
	ready            atomic.Bool
}

func (provider *recordingProvider) Profile(_ context.Context, guildID, channelID, ownerUserID string) (providerProfile, error) {
	provider.profileGuild, provider.profileChannel, provider.profileOwner = guildID, channelID, ownerUserID
	return provider.profile, provider.profileErr
}

func (provider *recordingProvider) RegisterCommands(_ context.Context, applicationID, guildID string) error {
	provider.registerApp, provider.registerGuild = applicationID, guildID
	return provider.registerErr
}

func (provider *recordingProvider) OpenGateway(context.Context) error { return provider.openErr }
func (provider *recordingProvider) Events() <-chan Event              { return provider.events }
func (provider *recordingProvider) GatewayReady() bool                { return provider.ready.Load() }

func (provider *recordingProvider) CreateInteractionResponse(_ context.Context, request providerResponse) error {
	provider.responses = append(provider.responses, request)
	return provider.interactionError
}

func (provider *recordingProvider) UpdateInteractionResponse(_ context.Context, request providerMessage) (string, error) {
	provider.updates = append(provider.updates, request)
	return "41", provider.updateError
}

func (provider *recordingProvider) CreateChannelMessage(_ context.Context, request providerMessage) (string, error) {
	provider.messages = append(provider.messages, request)
	return "42", provider.messageError
}

func (provider *recordingProvider) Close(context.Context) { provider.closed++ }

func newRecordingSession(t *testing.T) (*productionSession, *recordingProvider) {
	t.Helper()
	recorder := &recordingProvider{
		profile: providerProfile{
			ApplicationID: "4", GuildID: "1", ChannelID: "2", Intents: 0,
			CanViewChannel: true, CanSendMessages: true,
		},
		events: make(chan Event, 2),
	}
	recorder.ready.Store(true)
	adapter := &ProductionAdapter{newProvider: func(token string) (provider, error) {
		if token != "secret" {
			t.Fatalf("token = %q", token)
		}
		return recorder, nil
	}}
	sessionValue, err := adapter.Open(context.Background(), validOpenRequest())
	if err != nil {
		t.Fatal(err)
	}
	session := sessionValue.(*productionSession)
	return session, recorder
}

func TestProductionAdapterRejectsInvalidProfileAndRedactsFactoryFailure(t *testing.T) {
	adapter := &ProductionAdapter{newProvider: func(string) (provider, error) {
		return nil, errors.New("secret provider detail")
	}}
	request := validOpenRequest()
	request.Intents = 1
	if _, err := adapter.Open(context.Background(), request); err == nil {
		t.Fatal("accepted nonzero intents")
	}
	request = validOpenRequest()
	request.GuildID = "01"
	if _, err := adapter.Open(context.Background(), request); err == nil {
		t.Fatal("accepted noncanonical Discord ID")
	}
	request = validOpenRequest()
	_, err := adapter.Open(context.Background(), request)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("factory error = %v", err)
	}
}

func TestProductionIdentityRejectsMissingPermissionsAndRedactsProfileError(t *testing.T) {
	session, provider := newRecordingSession(t)
	provider.profile.CanSendMessages = false
	if _, err := session.Identity(context.Background()); err == nil {
		t.Fatal("accepted missing send permission")
	}
	session, provider = newRecordingSession(t)
	provider.profileErr = errors.New("secret provider body")
	_, err := session.Identity(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("profile error = %v", err)
	}
}

func TestProductionSessionIdentityAndEffectsUseExactProfile(t *testing.T) {
	session, provider := newRecordingSession(t)
	identity, err := session.Identity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if identity.ApplicationID != "4" || provider.profileGuild != "1" || provider.profileChannel != "2" || provider.profileOwner != "3" || provider.registerApp != "4" || provider.registerGuild != "1" {
		t.Fatalf("identity = %#v, provider = %#v", identity, provider)
	}

	ref := InteractionRef{ID: "5", ApplicationID: "4", Token: "memory-only"}
	if err := session.DeferInteraction(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	if err := session.RespondInteraction(context.Background(), ref, "result"); err != nil {
		t.Fatal(err)
	}
	if id, err := session.CompleteDeferredInteraction(context.Background(), ref, "done"); err != nil || id != "41" {
		t.Fatalf("complete = %q, %v", id, err)
	}
	if id, err := session.SendChannelMessage(context.Background(), OutboundMessage{Content: "mirror", Nonce: "tu_0123456789abcdef012345"}); err != nil || id != "42" {
		t.Fatalf("send = %q, %v", id, err)
	}

	if len(provider.responses) != 2 || provider.responses[0].Kind != responseDeferred || provider.responses[1].Kind != responseInitial {
		t.Fatalf("responses = %#v", provider.responses)
	}
	for _, response := range provider.responses {
		if !response.Ephemeral || response.Token != "memory-only" {
			t.Fatalf("unsafe response = %#v", response)
		}
	}
	if got := provider.updates[0]; !got.Ephemeral || got.Content != "done" {
		t.Fatalf("unsafe update = %#v", got)
	}
	if got := provider.messages[0]; got.ChannelID != "2" || got.Nonce != "tu_0123456789abcdef012345" || !got.EnforceNonce || got.Ephemeral {
		t.Fatalf("unsafe channel message = %#v", got)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	_ = session.Close()
	if provider.closed != 1 {
		t.Fatalf("close count = %d", provider.closed)
	}
}

func TestProductionSessionRejectsUnsafeEffectsAndRedactsProviderErrors(t *testing.T) {
	session, provider := newRecordingSession(t)
	if _, err := session.SendChannelMessage(context.Background(), OutboundMessage{Content: "x", Nonce: "tu_0123456789abcdef012345"}); err == nil {
		t.Fatal("send before identity succeeded")
	}
	if _, err := session.Identity(context.Background()); err != nil {
		t.Fatal(err)
	}
	ref := InteractionRef{ID: "5", ApplicationID: "4", Token: "memory-only"}
	for _, content := range []string{"", strings.Repeat("x", MaximumResponseBytes+1), string([]byte{0xff})} {
		if err := session.RespondInteraction(context.Background(), ref, content); err == nil {
			t.Fatalf("accepted unsafe content of length %d", len(content))
		}
	}
	if _, err := session.SendChannelMessage(context.Background(), OutboundMessage{Content: "x", Nonce: "bad"}); err == nil {
		t.Fatal("accepted unsafe nonce")
	}
	provider.interactionError = errors.New("provider leaked memory-only")
	err := session.DeferInteraction(context.Background(), ref)
	if err == nil || strings.Contains(err.Error(), "memory-only") {
		t.Fatalf("error = %v", err)
	}
	provider.messageError = errors.New("provider leaked secret")
	_, err = session.SendChannelMessage(context.Background(), OutboundMessage{Content: "x", Nonce: "tu_0123456789abcdef012345"})
	if err == nil || strings.Contains(err.Error(), "secret") || EffectOutcomeOf(err) != EffectOutcomeUnknown {
		t.Fatalf("error = %v", err)
	}
	provider.messageError = &rest.Error{Response: &http.Response{StatusCode: http.StatusTooManyRequests}}
	_, err = session.SendChannelMessage(context.Background(), OutboundMessage{Content: "x", Nonce: "tu_0123456789abcdef012345"})
	if EffectOutcomeOf(err) != EffectDefiniteNoEffect {
		t.Fatalf("rate-limit effect = %v, %v", EffectOutcomeOf(err), err)
	}
}

func TestProductionSessionRunsOnlyStructuredEvents(t *testing.T) {
	session, provider := newRecordingSession(t)
	provider.events <- Event{ID: "9", Command: CommandStatus}
	close(provider.events)
	var got []Event
	ready := false
	err := session.Run(context.Background(), func(value bool) { ready = value }, func(_ context.Context, event Event) error {
		got = append(got, event)
		return nil
	})
	if err == nil || !ready || !reflect.DeepEqual(got, []Event{{ID: "9", Command: CommandStatus}}) {
		t.Fatalf("ready = %v, events = %#v, err = %v", ready, got, err)
	}
}

func TestProductionSessionReportsGatewayReadinessTransitions(t *testing.T) {
	session, provider := newRecordingSession(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	transitions := make(chan bool, 4)
	done := make(chan error, 1)
	go func() {
		done <- session.Run(ctx, func(ready bool) { transitions <- ready }, func(context.Context, Event) error { return nil })
	}()
	waitTransition := func(want bool) {
		t.Helper()
		select {
		case got := <-transitions:
			if got != want {
				t.Fatalf("readiness transition=%v, want %v", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("readiness did not become %v", want)
		}
	}
	waitTransition(true)
	provider.ready.Store(false)
	waitTransition(false)
	provider.ready.Store(true)
	waitTransition(true)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("run error=%v", err)
	}
}

func TestGuildCommandsHaveExactScopedShape(t *testing.T) {
	commands := guildCommands()
	if len(commands) != 1 || commands[0].CommandName() != "teamup" {
		t.Fatalf("commands = %#v", commands)
	}
	data, err := json.Marshal(commands[0])
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Name    string `json:"name"`
		Options []struct {
			Name    string `json:"name"`
			Type    int    `json:"type"`
			Options []struct {
				Name      string `json:"name"`
				Type      int    `json:"type"`
				Required  bool   `json:"required"`
				MinLength *int   `json:"min_length"`
				MaxLength *int   `json:"max_length"`
				MinValue  *int   `json:"min_value"`
				MaxValue  *int   `json:"max_value"`
				Choices   []struct {
					Value string `json:"value"`
				} `json:"choices"`
			} `json:"options"`
		} `json:"options"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	if body.Name != "teamup" || len(body.Options) != 3 || body.Options[0].Name != "send" || body.Options[1].Name != "status" || body.Options[2].Name != "recent" {
		t.Fatalf("command body = %s", data)
	}
	if got := body.Options[0].Options; len(got) != 7 || got[0].Name != "channel" || !got[0].Required || got[1].Name != "recipient" || !got[1].Required || got[2].Name != "content" || !got[2].Required || got[3].Name != "importance" || !got[3].Required || got[4].Name != "method_id" || got[4].Required || got[5].Name != "method_version" || got[5].Required || got[5].Type != int(ddiscord.ApplicationCommandOptionTypeInt) || got[5].MinValue == nil || *got[5].MinValue != 1 || got[6].Name != "arguments" || got[6].Required {
		t.Fatalf("send options = %#v", got)
	} else {
		var values []string
		for _, choice := range got[3].Choices {
			values = append(values, choice.Value)
		}
		if !reflect.DeepEqual(values, []string{"low", "normal", "high", "critical"}) {
			t.Fatalf("importance choices = %v", values)
		}
	}
	if got := body.Options[2].Options; len(got) != 2 || got[0].Name != "channel" || got[1].Name != "limit" || got[1].MinValue == nil || *got[1].MinValue != 1 || got[1].MaxValue == nil || *got[1].MaxValue != 10 {
		t.Fatalf("recent options = %#v", got)
	}
}

func TestDisgoBodiesAlwaysDisableMentionsAndEnforceOutboundNonce(t *testing.T) {
	message := disgoMessage(providerMessage{Content: "x", Nonce: "tu_0123456789abcdef012345", EnforceNonce: true})
	data, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	mentions, ok := body["allowed_mentions"].(map[string]any)
	if !ok || len(mentions["parse"].([]any)) != 0 || body["nonce"] != "tu_0123456789abcdef012345" || body["enforce_nonce"] != true {
		t.Fatalf("message body = %s", data)
	}

	response := disgoInteractionResponse(providerResponse{Kind: responseDeferred})
	responseBody, err := response.ToBody()
	if err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(responseBody)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"allowed_mentions":{"parse":[]`) || !strings.Contains(string(data), `"flags":64`) {
		t.Fatalf("defer body = %s", data)
	}
	update, err := json.Marshal(disgoUpdateMessage(providerMessage{Content: "complete", Ephemeral: true}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(update), `"flags"`) || !strings.Contains(string(update), `"allowed_mentions":{"parse":[]`) {
		t.Fatalf("deferred completion body = %s", update)
	}
}

func TestDisgoInitialResponseIsAlsoEphemeralWithMentionsDisabled(t *testing.T) {
	body, err := disgoInteractionResponse(providerResponse{Kind: responseInitial, Content: "result"}).ToBody()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"type":4`) || !strings.Contains(string(data), `"flags":64`) || !strings.Contains(string(data), `"allowed_mentions":{"parse":[]`) {
		t.Fatalf("initial response body = %s", data)
	}
}

func TestConvertInteractionPreservesExactBoundedIdentifiersAndValues(t *testing.T) {
	raw := `{"id":"5","application_id":"4","type":2,"token":"memory-only","version":1,"guild_id":"1","channel":{"id":"2","type":0,"name":"bridge","permissions":"3072"},"member":{"user":{"id":"3","username":"owner","discriminator":"0"},"roles":[]},"data":{"id":"6","name":"teamup","type":1,"options":[{"name":"send","type":1,"options":[{"name":"content","type":3,"value":"hello"},{"name":"limit","type":4,"value":7}]}]}}`
	interaction, err := ddiscord.UnmarshalInteraction([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	command, ok := interaction.(ddiscord.ApplicationCommandInteraction)
	if !ok {
		t.Fatalf("interaction = %T", interaction)
	}
	event := convertInteraction(command)
	if event.Malformed || event.ID != "5" || event.ApplicationID != "4" || event.GuildID != "1" || event.ChannelID != "2" || event.UserID != "3" || event.Token != "memory-only" || event.Command != CommandSend {
		t.Fatalf("event = %#v", event)
	}
	wantOptions := []Option{{Name: "content", Kind: OptionKindString, String: "hello"}, {Name: "limit", Kind: OptionKindInteger, Integer: 7}}
	if !reflect.DeepEqual(event.Options, wantOptions) {
		t.Fatalf("options = %#v", event.Options)
	}
}

func TestConvertInteractionDropsOversizedToken(t *testing.T) {
	raw := `{"id":"5","application_id":"4","type":2,"token":"` + strings.Repeat("x", MaximumInteractionTokenBytes+1) + `","version":1,"guild_id":"1","channel":{"id":"2","type":0,"name":"bridge"},"member":{"user":{"id":"3","username":"owner","discriminator":"0"},"roles":[]},"data":{"id":"6","name":"teamup","type":1,"options":[{"name":"status","type":1}]}}`
	interaction, err := ddiscord.UnmarshalInteraction([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	event := convertInteraction(interaction.(ddiscord.ApplicationCommandInteraction))
	if !event.Malformed || event.Token != "" {
		t.Fatalf("event retained unsafe token: %#v", event)
	}
}

func TestEffectivePermissionsRequireOnlyViewAndSend(t *testing.T) {
	guildID, botID, roleID := snowflake.ID(1), snowflake.ID(3), snowflake.ID(7)
	guild := ddiscord.RestGuild{Guild: ddiscord.Guild{ID: guildID, OwnerID: snowflake.ID(9)}, Roles: []ddiscord.Role{
		{ID: guildID, Permissions: ddiscord.PermissionViewChannel},
		{ID: roleID, Permissions: ddiscord.PermissionSendMessages | ddiscord.PermissionReadMessageHistory},
	}}
	var channel ddiscord.GuildTextChannel
	if err := json.Unmarshal([]byte(`{"id":"2","guild_id":"1","type":0,"name":"bridge","position":0,"permission_overwrites":[{"id":"1","type":0,"allow":"2048","deny":"2048"}]}`), &channel); err != nil {
		t.Fatal(err)
	}
	member := ddiscord.Member{User: ddiscord.User{ID: botID}, GuildID: guildID, RoleIDs: []snowflake.ID{roleID}}
	permissions := effectivePermissions(guild, channel, member, time.Now())
	if !permissions.Has(ddiscord.PermissionViewChannel, ddiscord.PermissionSendMessages, ddiscord.PermissionReadMessageHistory) {
		t.Fatalf("permissions = %v", permissions)
	}
	identity := validIdentity()
	if err := ValidateIdentity(identity, validOpenRequest()); err != nil {
		t.Fatalf("extra ACL was rejected: %v", err)
	}
}

func TestResponseLimitTransportRejectsOversizedBody(t *testing.T) {
	base := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("12345"))}, nil
	})
	transport := responseLimitTransport{base: base, maximum: 4}
	response, err := transport.RoundTrip(&http.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(response.Body); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("read error = %v", err)
	}
}

func TestResponseLimitTransportRejectsInvalidLimitWithoutCallingBase(t *testing.T) {
	called := false
	transport := responseLimitTransport{base: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return nil, nil
	})}
	if _, err := transport.RoundTrip(&http.Request{}); err == nil || called {
		t.Fatalf("err = %v, called = %v", err, called)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (function roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}
