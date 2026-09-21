// Package discord defines the narrow provider boundary used by the bridge.
// Provider-library types must not cross this boundary.
package discord

import (
	"context"
	"errors"
)

const GatewayIntentsNone uint64 = 0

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

// Event is deliberately provider-neutral and bounded. Checkpoint 5 will add
// the selected structured application-command payloads without exposing a
// Discord client library to the service package.
type Event struct {
	Kind string
	ID   string
}

type EventHandler func(context.Context, Event) error

type Adapter interface {
	Open(context.Context, OpenRequest) (Session, error)
}

type Session interface {
	Identity(context.Context) (Identity, error)
	Run(context.Context, EventHandler) error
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
