package discord

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	ddiscord "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/gorilla/websocket"
)

const (
	maximumProviderResponseBytes int64 = 8 << 20
	maximumGatewayMessageBytes   int64 = 8 << 20
)

var noncePattern = regexp.MustCompile(`^tu_[0-9a-f]{22}$`)

type providerProfile struct {
	ApplicationID   string
	GuildID         string
	ChannelID       string
	Intents         uint64
	CanViewChannel  bool
	CanSendMessages bool
}

type responseKind uint8

const (
	responseDeferred responseKind = iota + 1
	responseInitial
)

type providerResponse struct {
	Kind          responseKind
	InteractionID string
	ApplicationID string
	Token         string
	Content       string
	Ephemeral     bool
}

type providerMessage struct {
	ApplicationID string
	ChannelID     string
	Token         string
	Content       string
	Nonce         string
	EnforceNonce  bool
	Ephemeral     bool
}

type provider interface {
	Profile(context.Context, string, string, string) (providerProfile, error)
	RegisterCommands(context.Context, string, string) error
	OpenGateway(context.Context) error
	GatewayReady() bool
	Events() <-chan Event
	CreateInteractionResponse(context.Context, providerResponse) error
	UpdateInteractionResponse(context.Context, providerMessage) (string, error)
	CreateChannelMessage(context.Context, providerMessage) (string, error)
	Close(context.Context)
}

type providerFactory func(string) (provider, error)

// ProductionAdapter is the pinned disgo-backed Discord transport.
type ProductionAdapter struct{ newProvider providerFactory }

func NewProductionAdapter() Adapter {
	return &ProductionAdapter{newProvider: newDisgoProvider}
}

func (adapter *ProductionAdapter) Open(_ context.Context, request OpenRequest) (Session, error) {
	if adapter == nil || adapter.newProvider == nil {
		return nil, errors.New("Discord provider factory is unavailable")
	}
	if request.Token == "" || request.Intents != GatewayIntentsNone {
		return nil, errors.New("Discord token and exact zero-intent profile are required")
	}
	for _, id := range []string{request.GuildID, request.ChannelID, request.OwnerUserID} {
		if _, err := parseID(id); err != nil {
			return nil, errors.New("Discord scope contains an invalid ID")
		}
	}
	transport, err := adapter.newProvider(request.Token)
	if err != nil {
		return nil, errors.New("initialize Discord provider")
	}
	return &productionSession{request: request, provider: transport}, nil
}

type productionSession struct {
	request  OpenRequest
	provider provider

	identityMu sync.Mutex
	identity   *Identity
	closeOnce  sync.Once
}

func (session *productionSession) Identity(ctx context.Context) (Identity, error) {
	session.identityMu.Lock()
	defer session.identityMu.Unlock()
	if session.identity != nil {
		return *session.identity, nil
	}
	profile, err := session.provider.Profile(ctx, session.request.GuildID, session.request.ChannelID, session.request.OwnerUserID)
	if err != nil {
		return Identity{}, errors.New("read authenticated Discord application and channel profile")
	}
	identity := Identity{
		ApplicationID: profile.ApplicationID, GuildID: profile.GuildID, ChannelID: profile.ChannelID,
		OwnerUserID: session.request.OwnerUserID, Intents: profile.Intents,
		CanViewChannel: profile.CanViewChannel, CanSendMessages: profile.CanSendMessages,
	}
	if err := ValidateIdentity(identity, session.request); err != nil {
		return Identity{}, err
	}
	if err := session.provider.RegisterCommands(ctx, identity.ApplicationID, identity.GuildID); err != nil {
		return Identity{}, errors.New("register Discord guild commands")
	}
	session.identity = &identity
	return identity, nil
}

func (session *productionSession) Run(ctx context.Context, readiness func(bool), handler EventHandler) error {
	if readiness == nil || handler == nil {
		return errors.New("Discord ready and event handlers are required")
	}
	if err := session.provider.OpenGateway(ctx); err != nil {
		return errors.New("open Discord Gateway")
	}
	connected := session.provider.GatewayReady()
	readiness(connected)
	status := time.NewTicker(100 * time.Millisecond)
	defer status.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-status.C:
			current := session.provider.GatewayReady()
			if current != connected {
				connected = current
				readiness(current)
			}
		case event, ok := <-session.provider.Events():
			if !ok {
				return errors.New("Discord interaction stream closed")
			}
			if err := handler(ctx, event); err != nil {
				return err
			}
		}
	}
}

func (session *productionSession) DeferInteraction(ctx context.Context, ref InteractionRef) error {
	if err := session.validateRef(ref); err != nil {
		return err
	}
	if err := session.provider.CreateInteractionResponse(ctx, providerResponse{
		Kind: responseDeferred, InteractionID: ref.ID, ApplicationID: ref.ApplicationID, Token: ref.Token,
		Ephemeral: true,
	}); err != nil {
		return errors.New("defer Discord interaction")
	}
	return nil
}

func (session *productionSession) RespondInteraction(ctx context.Context, ref InteractionRef, content string) error {
	if err := session.validateRef(ref); err != nil {
		return err
	}
	if err := validateContent(content); err != nil {
		return err
	}
	if err := session.provider.CreateInteractionResponse(ctx, providerResponse{
		Kind: responseInitial, InteractionID: ref.ID, ApplicationID: ref.ApplicationID, Token: ref.Token,
		Content: content, Ephemeral: true,
	}); err != nil {
		return errors.New("respond to Discord interaction")
	}
	return nil
}

func (session *productionSession) CompleteDeferredInteraction(ctx context.Context, ref InteractionRef, content string) (string, error) {
	if err := session.validateRef(ref); err != nil {
		return "", err
	}
	if err := validateContent(content); err != nil {
		return "", err
	}
	id, err := session.provider.UpdateInteractionResponse(ctx, providerMessage{
		ApplicationID: ref.ApplicationID, Token: ref.Token, Content: content,
		Ephemeral: true,
	})
	if err != nil {
		return "", errors.New("complete deferred Discord interaction")
	}
	return id, nil
}

func (session *productionSession) SendChannelMessage(ctx context.Context, message OutboundMessage) (string, error) {
	if err := validateContent(message.Content); err != nil {
		return "", err
	}
	if !noncePattern.MatchString(message.Nonce) {
		return "", errors.New("Discord outbound nonce must use the Teamup deterministic format")
	}
	applicationID := ""
	session.identityMu.Lock()
	if session.identity != nil {
		applicationID = session.identity.ApplicationID
	}
	session.identityMu.Unlock()
	if applicationID == "" {
		return "", errors.New("Discord identity has not been validated")
	}
	id, err := session.provider.CreateChannelMessage(ctx, providerMessage{
		ApplicationID: applicationID, ChannelID: session.request.ChannelID, Content: message.Content,
		Nonce: message.Nonce, EnforceNonce: true,
	})
	if err != nil {
		return "", classifyOutboundError(err)
	}
	return id, nil
}

type providerEffectError struct {
	outcome EffectOutcome
	cause   error
}

func (failure *providerEffectError) Error() string { return failure.cause.Error() }
func (failure *providerEffectError) Unwrap() error { return failure.cause }

func classifyOutboundError(err error) error {
	if err == nil {
		return nil
	}
	outcome := EffectOutcomeUnknown
	var classified *providerEffectError
	if errors.As(err, &classified) {
		outcome = classified.outcome
	} else {
		var response *rest.Error
		if errors.As(err, &response) && response.Response != nil &&
			response.Response.StatusCode >= http.StatusBadRequest && response.Response.StatusCode < http.StatusInternalServerError {
			outcome = EffectDefiniteNoEffect
		}
	}
	return &EffectError{Outcome: outcome}
}

func (session *productionSession) validateRef(ref InteractionRef) error {
	if _, err := parseID(ref.ID); err != nil {
		return errors.New("invalid Discord interaction ID")
	}
	if _, err := parseID(ref.ApplicationID); err != nil {
		return errors.New("invalid Discord application ID")
	}
	if ref.Token == "" || len(ref.Token) > MaximumInteractionTokenBytes || !utf8.ValidString(ref.Token) {
		return errors.New("invalid Discord interaction token")
	}
	session.identityMu.Lock()
	defer session.identityMu.Unlock()
	if session.identity == nil || session.identity.ApplicationID != ref.ApplicationID {
		return errors.New("Discord interaction application does not match authenticated identity")
	}
	return nil
}

func (session *productionSession) Close() error {
	session.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		session.provider.Close(ctx)
	})
	return nil
}

func validateContent(content string) error {
	if content == "" || len(content) > MaximumResponseBytes || !utf8.ValidString(content) {
		return fmt.Errorf("Discord content must be valid UTF-8 between 1 and %d bytes", MaximumResponseBytes)
	}
	return nil
}

type disgoProvider struct {
	client *bot.Client
	events chan Event
}

func newDisgoProvider(token string) (provider, error) {
	eventChannel := make(chan Event, 64)
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	httpClient := &http.Client{
		Timeout:   20 * time.Second,
		Transport: responseLimitTransport{base: http.DefaultTransport, maximum: maximumProviderResponseBytes},
	}
	client, err := disgo.New(token,
		bot.WithLogger(discardLogger),
		bot.WithRestClientConfigOpts(rest.WithLogger(discardLogger), rest.WithHTTPClient(httpClient)),
		bot.WithRestConfigOpts(rest.WithDefaultAllowedMentions(emptyAllowedMentions())),
		bot.WithGatewayConfigOpts(
			gateway.WithIntents(gateway.IntentsNone),
			gateway.WithCompression(gateway.CompressionNone),
			gateway.WithDialer(newGatewayDialer(maximumGatewayMessageBytes)),
		),
		bot.WithEventListenerFunc(func(event *events.ApplicationCommandInteractionCreate) {
			eventChannel <- convertInteraction(event.ApplicationCommandInteraction)
		}),
	)
	if err != nil {
		return nil, err
	}
	return &disgoProvider{client: client, events: eventChannel}, nil
}

func newGatewayDialer(readLimit int64) *websocket.Dialer {
	dialer := *websocket.DefaultDialer
	dialer.ReadLimit = readLimit
	return &dialer
}

func (provider *disgoProvider) Profile(ctx context.Context, guildIDText, channelIDText, ownerUserIDText string) (providerProfile, error) {
	guildID, err := parseID(guildIDText)
	if err != nil {
		return providerProfile{}, err
	}
	channelID, err := parseID(channelIDText)
	if err != nil {
		return providerProfile{}, err
	}
	ownerUserID, err := parseID(ownerUserIDText)
	if err != nil {
		return providerProfile{}, err
	}
	application, err := provider.client.Rest.GetCurrentApplication(rest.WithCtx(ctx))
	if err != nil || application == nil || application.ID == 0 || application.Bot == nil || application.Bot.ID == 0 {
		return providerProfile{}, errors.New("current Discord application has no bot identity")
	}
	guild, err := provider.client.Rest.GetGuild(guildID, false, rest.WithCtx(ctx))
	if err != nil || guild == nil || guild.ID != guildID {
		return providerProfile{}, errors.New("configured Discord guild is unavailable")
	}
	channel, err := provider.client.Rest.GetChannel(channelID, rest.WithCtx(ctx))
	if err != nil {
		return providerProfile{}, errors.New("configured Discord channel is unavailable")
	}
	textChannel, ok := channel.(ddiscord.GuildTextChannel)
	if !ok || textChannel.GuildID() != guildID {
		return providerProfile{}, errors.New("configured Discord channel is not a guild text channel")
	}
	member, err := provider.client.Rest.GetMember(guildID, application.Bot.ID, rest.WithCtx(ctx))
	if err != nil || member == nil {
		return providerProfile{}, errors.New("Discord bot guild membership is unavailable")
	}
	owner, err := provider.client.Rest.GetMember(guildID, ownerUserID, rest.WithCtx(ctx))
	if err != nil || owner == nil || owner.User.ID != ownerUserID {
		return providerProfile{}, errors.New("configured Discord owner is not a guild member")
	}
	permissions := effectivePermissions(*guild, textChannel, *member, time.Now())
	return providerProfile{
		ApplicationID: application.ID.String(), GuildID: guild.ID.String(), ChannelID: textChannel.ID().String(),
		Intents:         uint64(provider.client.Gateway.Intents()),
		CanViewChannel:  permissions.Has(ddiscord.PermissionViewChannel),
		CanSendMessages: permissions.Has(ddiscord.PermissionSendMessages),
	}, nil
}

func (provider *disgoProvider) RegisterCommands(ctx context.Context, applicationIDText, guildIDText string) error {
	applicationID, err := parseID(applicationIDText)
	if err != nil {
		return err
	}
	guildID, err := parseID(guildIDText)
	if err != nil {
		return err
	}
	_, err = provider.client.Rest.SetGuildCommands(applicationID, guildID, guildCommands(), rest.WithCtx(ctx))
	return err
}

func (provider *disgoProvider) OpenGateway(ctx context.Context) error {
	return provider.client.OpenGateway(ctx)
}

func (provider *disgoProvider) Events() <-chan Event { return provider.events }

func (provider *disgoProvider) GatewayReady() bool {
	return provider.client.Gateway.Status() == gateway.StatusReady
}

func (provider *disgoProvider) CreateInteractionResponse(ctx context.Context, request providerResponse) error {
	interactionID, err := parseID(request.InteractionID)
	if err != nil {
		return err
	}
	return provider.client.Rest.CreateInteractionResponse(interactionID, request.Token, disgoInteractionResponse(request), rest.WithCtx(ctx))
}

func (provider *disgoProvider) UpdateInteractionResponse(ctx context.Context, request providerMessage) (string, error) {
	applicationID, err := parseID(request.ApplicationID)
	if err != nil {
		return "", err
	}
	message, err := provider.client.Rest.UpdateInteractionResponse(applicationID, request.Token, disgoUpdateMessage(request), rest.WithCtx(ctx))
	if err != nil {
		return "", err
	}
	if message == nil || message.ID == 0 {
		return "", errors.New("Discord returned a malformed interaction response")
	}
	return message.ID.String(), nil
}

func (provider *disgoProvider) CreateChannelMessage(ctx context.Context, request providerMessage) (string, error) {
	channelID, err := parseID(request.ChannelID)
	if err != nil {
		return "", err
	}
	message, err := provider.client.Rest.CreateMessage(channelID, disgoMessage(request), rest.WithCtx(ctx))
	if err != nil {
		return "", err
	}
	if message == nil || message.ID == 0 {
		return "", errors.New("Discord returned a malformed message response")
	}
	return message.ID.String(), nil
}

func (provider *disgoProvider) Close(ctx context.Context) { provider.client.Close(ctx) }

func disgoMessage(request providerMessage) ddiscord.MessageCreate {
	flags := ddiscord.MessageFlags(0)
	if request.Ephemeral {
		flags = flags.Add(ddiscord.MessageFlagEphemeral)
	}
	return ddiscord.MessageCreate{
		Content: request.Content, Nonce: request.Nonce, EnforceNonce: request.EnforceNonce,
		Flags: flags, AllowedMentions: allowedMentions(),
	}
}

func disgoInteractionResponse(request providerResponse) ddiscord.InteractionResponse {
	responseType := ddiscord.InteractionResponseTypeCreateMessage
	if request.Kind == responseDeferred {
		responseType = ddiscord.InteractionResponseTypeDeferredCreateMessage
	}
	return ddiscord.InteractionResponse{
		Type: responseType,
		Data: ddiscord.MessageCreate{
			Content: request.Content, Flags: ddiscord.MessageFlagEphemeral,
			AllowedMentions: allowedMentions(),
		},
	}
}

func disgoUpdateMessage(request providerMessage) ddiscord.MessageUpdate {
	content := request.Content
	return ddiscord.MessageUpdate{Content: &content, AllowedMentions: allowedMentions()}
}

func emptyAllowedMentions() ddiscord.AllowedMentions {
	return ddiscord.AllowedMentions{Parse: []ddiscord.AllowedMentionType{}, Roles: []snowflake.ID{}, Users: []snowflake.ID{}}
}

func allowedMentions() *ddiscord.AllowedMentions {
	mentions := emptyAllowedMentions()
	return &mentions
}

func guildCommands() []ddiscord.ApplicationCommandCreate {
	one, ten := 1, 10
	contentMin, contentMax := 1, MaximumResponseBytes
	return []ddiscord.ApplicationCommandCreate{ddiscord.SlashCommandCreate{
		Name: "teamup", Description: "Communicate with the local Teamup room",
		Options: []ddiscord.ApplicationCommandOption{
			ddiscord.ApplicationCommandOptionSubCommand{Name: "send", Description: "Send one message to one Teamup member", Options: []ddiscord.ApplicationCommandOption{
				ddiscord.ApplicationCommandOptionString{Name: "channel", Description: "Teamup channel ID", Required: true, MinLength: &contentMin, MaxLength: &contentMax},
				ddiscord.ApplicationCommandOptionString{Name: "recipient", Description: "One Teamup member ID", Required: true, MinLength: &contentMin, MaxLength: &contentMax},
				ddiscord.ApplicationCommandOptionString{Name: "content", Description: "Plain-text message", Required: true, MinLength: &contentMin, MaxLength: &contentMax},
				ddiscord.ApplicationCommandOptionString{Name: "importance", Description: "Message importance", Required: true, Choices: []ddiscord.ApplicationCommandOptionChoiceString{{Name: "low", Value: "low"}, {Name: "normal", Value: "normal"}, {Name: "high", Value: "high"}, {Name: "critical", Value: "critical"}}},
				ddiscord.ApplicationCommandOptionString{Name: "method_id", Description: "Agent delivery method ID"},
				ddiscord.ApplicationCommandOptionInt{Name: "method_version", Description: "Agent delivery contract version", MinValue: &one},
				ddiscord.ApplicationCommandOptionString{Name: "arguments", Description: "Optional delivery arguments as a JSON object", MinLength: &contentMin, MaxLength: &contentMax},
			}},
			ddiscord.ApplicationCommandOptionSubCommand{Name: "status", Description: "Show bounded Teamup room and bridge status"},
			ddiscord.ApplicationCommandOptionSubCommand{Name: "recent", Description: "Show recent messages addressed to you", Options: []ddiscord.ApplicationCommandOption{
				ddiscord.ApplicationCommandOptionString{Name: "channel", Description: "Optional Teamup channel ID"},
				ddiscord.ApplicationCommandOptionInt{Name: "limit", Description: "Number of messages (default 5)", MinValue: &one, MaxValue: &ten},
			}},
		},
	}}
}

func convertInteraction(interaction ddiscord.ApplicationCommandInteraction) Event {
	// Conversion only enforces provider framing and memory bounds. The command
	// behavior layer remains responsible for each command's option allowlist,
	// required fields, cross-field rules, and Teamup identifier validation.
	event := Event{
		ID: interaction.ID().String(), ApplicationID: interaction.ApplicationID().String(),
		UserID: interaction.User().ID.String(), Malformed: true,
	}
	if token := interaction.Token(); token == "" || len(token) > MaximumInteractionTokenBytes || !utf8.ValidString(token) {
		return event
	} else {
		event.Token = token
	}
	if guildID := interaction.GuildID(); guildID != nil {
		event.GuildID = guildID.String()
	}
	if channel := interaction.Channel().MessageChannel; channel != nil {
		event.ChannelID = channel.ID().String()
	}
	data, ok := interaction.Data.(ddiscord.SlashCommandInteractionData)
	if !ok || data.CommandName() != "teamup" || data.SubCommandName == nil || data.SubCommandGroupName != nil || len(data.Options) > MaximumOptionCount {
		return event
	}
	event.Command = Command(*data.SubCommandName)
	if event.Command != CommandSend && event.Command != CommandStatus && event.Command != CommandRecent {
		return event
	}
	names := make([]string, 0, len(data.Options))
	for name := range data.Options {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		option := data.Options[name]
		if name == "" || len(name) > MaximumOptionNameBytes {
			return event
		}
		switch option.Type {
		case ddiscord.ApplicationCommandOptionTypeString:
			value := option.String()
			if len(value) > MaximumOptionStringBytes || !utf8.ValidString(value) {
				return event
			}
			event.Options = append(event.Options, Option{Name: name, Kind: OptionKindString, String: value})
		case ddiscord.ApplicationCommandOptionTypeInt:
			event.Options = append(event.Options, Option{Name: name, Kind: OptionKindInteger, Integer: int64(option.Int())})
		default:
			return event
		}
	}
	event.Malformed = false
	return event
}

func effectivePermissions(guild ddiscord.RestGuild, channel ddiscord.GuildChannel, member ddiscord.Member, now time.Time) ddiscord.Permissions {
	if guild.OwnerID == member.User.ID {
		return ddiscord.PermissionsAll
	}
	roles := make(map[snowflake.ID]ddiscord.Role, len(guild.Roles))
	for _, role := range guild.Roles {
		roles[role.ID] = role
	}
	permissions := ddiscord.Permissions(0)
	if role, ok := roles[guild.ID]; ok {
		permissions = role.Permissions
	}
	for _, roleID := range member.RoleIDs {
		if role, ok := roles[roleID]; ok {
			permissions = permissions.Add(role.Permissions)
		}
	}
	if permissions.Has(ddiscord.PermissionAdministrator) {
		return ddiscord.PermissionsAll
	}
	if overwrite, ok := channel.PermissionOverwrites().Role(guild.ID); ok {
		permissions = permissions.Remove(overwrite.Deny).Add(overwrite.Allow)
	}
	var allow, deny ddiscord.Permissions
	for _, roleID := range member.RoleIDs {
		if overwrite, ok := channel.PermissionOverwrites().Role(roleID); ok {
			allow = allow.Add(overwrite.Allow)
			deny = deny.Add(overwrite.Deny)
		}
	}
	permissions = permissions.Remove(deny).Add(allow)
	if overwrite, ok := channel.PermissionOverwrites().Member(member.User.ID); ok {
		permissions = permissions.Remove(overwrite.Deny).Add(overwrite.Allow)
	}
	if member.CommunicationDisabledUntil != nil && member.CommunicationDisabledUntil.After(now) {
		permissions &= ddiscord.PermissionViewChannel | ddiscord.PermissionReadMessageHistory
	}
	return permissions
}

func parseID(value string) (snowflake.ID, error) {
	id, err := snowflake.Parse(value)
	if err != nil || id == 0 || id.String() != value {
		return 0, errors.New("invalid Discord ID")
	}
	return id, nil
}

type responseLimitTransport struct {
	base    http.RoundTripper
	maximum int64
}

func (transport responseLimitTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if transport.maximum <= 0 {
		return nil, errors.New("Discord response limit must be positive")
	}
	base := transport.base
	if base == nil {
		base = http.DefaultTransport
	}
	response, err := base.RoundTrip(request)
	if err != nil || response == nil || response.Body == nil {
		return response, err
	}
	response.Body = &limitedResponseBody{body: response.Body, remaining: transport.maximum}
	return response, nil
}

type limitedResponseBody struct {
	body      io.ReadCloser
	remaining int64
	exceeded  bool
}

func (body *limitedResponseBody) Read(buffer []byte) (int, error) {
	if body.exceeded {
		return 0, errors.New("Discord response exceeds configured limit")
	}
	if body.remaining == 0 {
		var probe [1]byte
		n, err := body.body.Read(probe[:])
		if n > 0 {
			body.exceeded = true
			return 0, errors.New("Discord response exceeds configured limit")
		}
		return 0, err
	}
	if int64(len(buffer)) > body.remaining {
		buffer = buffer[:body.remaining]
	}
	n, err := body.body.Read(buffer)
	body.remaining -= int64(n)
	return n, err
}

func (body *limitedResponseBody) Close() error { return body.body.Close() }
