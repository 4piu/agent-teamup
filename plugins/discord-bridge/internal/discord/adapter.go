// Package discord defines the narrow provider boundary used by the bridge.
// Provider-library types must not cross this boundary.
package discord

import (
	"context"
	"errors"
)

const GatewayIntentsNone uint64 = 0

const (
	MaximumInteractionTokenBytes = 4096
	MaximumResponseBytes         = 2000
	MaximumOptionCount           = 25
	MaximumOptionNameBytes       = 32
	MaximumOptionStringBytes     = 2000
)

type OpenRequest struct {
	Token       string
	GuildID     string
	ChannelID   string
	OwnerUserID string
	Intents     uint64
}

type Identity struct {
	ApplicationID   string
	GuildID         string
	ChannelID       string
	OwnerUserID     string
	Intents         uint64
	CanViewChannel  bool
	CanSendMessages bool
}

type Command string

const (
	CommandSend   Command = "send"
	CommandStatus Command = "status"
	CommandRecent Command = "recent"
)

type OptionKind string

const (
	OptionKindString  OptionKind = "string"
	OptionKindInteger OptionKind = "integer"
)

type Option struct {
	Name    string
	Kind    OptionKind
	String  string
	Integer int64
}

// Event is deliberately provider-neutral and bounded. Token is memory-only
// response authority and must never be persisted or logged.
type Event struct {
	ID            string
	ApplicationID string
	GuildID       string
	ChannelID     string
	UserID        string
	Token         string
	Command       Command
	Options       []Option
	Malformed     bool
}

type InteractionRef struct {
	ID            string
	ApplicationID string
	Token         string
}

type OutboundMessage struct {
	Content string
	Nonce   string
}

type EffectOutcome string

const (
	EffectDefiniteNoEffect EffectOutcome = "definite_no_effect"
	EffectOutcomeUnknown   EffectOutcome = "outcome_unknown"
)

// EffectError reports only the provider-effect boundary needed by the durable
// bridge journal. It deliberately excludes provider bodies, credentials, and
// retry details. Rate limits are already handled by the pinned SDK before it
// returns a terminal error.
type EffectError struct{ Outcome EffectOutcome }

func (failure *EffectError) Error() string { return "Discord channel message was not confirmed" }

func EffectOutcomeOf(err error) EffectOutcome {
	var failure *EffectError
	if errors.As(err, &failure) && failure.Outcome == EffectDefiniteNoEffect {
		return EffectDefiniteNoEffect
	}
	return EffectOutcomeUnknown
}

type EventHandler func(context.Context, Event) error

type Adapter interface {
	Open(context.Context, OpenRequest) (Session, error)
}

type Session interface {
	Identity(context.Context) (Identity, error)
	Run(context.Context, func(bool), EventHandler) error
	DeferInteraction(context.Context, InteractionRef) error
	RespondInteraction(context.Context, InteractionRef, string) error
	CompleteDeferredInteraction(context.Context, InteractionRef, string) (string, error)
	SendChannelMessage(context.Context, OutboundMessage) (string, error)
	Close() error
}

func ValidateIdentity(identity Identity, request OpenRequest) error {
	if identity.ApplicationID == "" || identity.GuildID != request.GuildID || identity.ChannelID != request.ChannelID ||
		identity.OwnerUserID != request.OwnerUserID || identity.Intents != GatewayIntentsNone {
		return errors.New("Discord authenticated identity or configured scope does not match")
	}
	if !identity.CanViewChannel || !identity.CanSendMessages {
		return errors.New("Discord channel permissions do not match the bridge profile")
	}
	return nil
}
