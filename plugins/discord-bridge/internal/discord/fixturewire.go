//go:build teamup_discord_fixture

package discord

// This file implements the process-level conformance provider. It deliberately
// sits behind ProductionAdapter so composed tests exercise production session
// validation and effect translation. It is excluded from ordinary builds.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	fixtureTokenPrefix       = "teamup-fixture-unix:"
	maximumFixtureWireBytes  = 64 << 10
	maximumFixtureEventBytes = 16 << 10
)

type fixtureWireProvider struct {
	client *http.Client
	events chan Event

	mu       sync.Mutex
	stream   io.ReadCloser
	ready    bool
	closed   bool
	closeOne sync.Once
	eventEnd sync.Once
}

// NewFixtureWireAdapter returns the conformance-only provider constructor.
func NewFixtureWireAdapter() Adapter {
	return &ProductionAdapter{newProvider: newFixtureWireProvider}
}

func newFixtureWireProvider(token string) (provider, error) {
	socketPath := strings.TrimPrefix(token, fixtureTokenPrefix)
	if socketPath == token || !filepath.IsAbs(socketPath) || filepath.Clean(socketPath) != socketPath || strings.IndexByte(socketPath, 0) >= 0 {
		return nil, errors.New("fixture token does not name a canonical absolute Unix socket")
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	}}
	return &fixtureWireProvider{client: &http.Client{Transport: transport}, events: make(chan Event, 64)}, nil
}

func (wire *fixtureWireProvider) Profile(ctx context.Context, guildID, channelID, ownerUserID string) (providerProfile, error) {
	var result providerProfile
	err := wire.call(ctx, http.MethodPost, "/profile", map[string]any{
		"guild_id": guildID, "channel_id": channelID, "owner_user_id": ownerUserID,
	}, &result)
	return result, err
}

func (wire *fixtureWireProvider) RegisterCommands(ctx context.Context, applicationID, guildID string) error {
	return wire.call(ctx, http.MethodPost, "/commands", map[string]any{
		"application_id": applicationID, "guild_id": guildID, "scope": "guild", "intents": GatewayIntentsNone,
	}, nil)
}

func (wire *fixtureWireProvider) OpenGateway(ctx context.Context) error {
	response, err := wire.openGatewayStream(ctx)
	if err != nil {
		return err
	}
	if !wire.installStream(response.Body) {
		response.Body.Close()
		return errors.New("fixture provider is closed")
	}
	go wire.runGateway(ctx, response.Body)
	return nil
}

func (wire *fixtureWireProvider) openGatewayStream(ctx context.Context) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://discord.fixture/gateway", nil)
	if err != nil {
		return nil, err
	}
	response, err := wire.client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		return nil, fixtureWireStatusError(response)
	}
	return response, nil
}

func (wire *fixtureWireProvider) installStream(stream io.ReadCloser) bool {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	if wire.closed {
		return false
	}
	wire.stream = stream
	wire.ready = true
	return true
}

func (wire *fixtureWireProvider) Events() <-chan Event { return wire.events }

func (wire *fixtureWireProvider) GatewayReady() bool {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	return wire.ready && !wire.closed
}

func (wire *fixtureWireProvider) CreateInteractionResponse(ctx context.Context, request providerResponse) error {
	kind := "initial"
	if request.Kind == responseDeferred {
		kind = "deferred"
	}
	return wire.call(ctx, http.MethodPost, "/interaction/respond", map[string]any{
		"kind": kind, "interaction_id": request.InteractionID, "application_id": request.ApplicationID,
		"token": request.Token, "content": request.Content, "ephemeral": request.Ephemeral,
		"allowed_mentions": map[string]any{"parse": []string{}},
	}, nil)
}

func (wire *fixtureWireProvider) UpdateInteractionResponse(ctx context.Context, request providerMessage) (string, error) {
	var result struct {
		ID string `json:"id"`
	}
	err := wire.call(ctx, http.MethodPost, "/interaction/complete", map[string]any{
		"application_id": request.ApplicationID, "token": request.Token, "content": request.Content,
		"ephemeral": request.Ephemeral, "allowed_mentions": map[string]any{"parse": []string{}},
	}, &result)
	return result.ID, err
}

func (wire *fixtureWireProvider) CreateChannelMessage(ctx context.Context, request providerMessage) (string, error) {
	var result struct {
		ID string `json:"id"`
	}
	err := wire.call(ctx, http.MethodPost, "/messages", map[string]any{
		"application_id": request.ApplicationID, "channel_id": request.ChannelID, "content": request.Content,
		"nonce": request.Nonce, "enforce_nonce": request.EnforceNonce,
		"allowed_mentions": map[string]any{"parse": []string{}},
	}, &result)
	return result.ID, err
}

func (wire *fixtureWireProvider) Close(context.Context) {
	wire.closeOne.Do(func() {
		wire.mu.Lock()
		wire.closed = true
		wire.ready = false
		stream := wire.stream
		wire.mu.Unlock()
		if stream != nil {
			_ = stream.Close()
		}
		wire.client.CloseIdleConnections()
	})
}

func (wire *fixtureWireProvider) call(ctx context.Context, method, path string, input, output any) error {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return err
		}
		if len(encoded) > maximumFixtureWireBytes {
			return errors.New("fixture request exceeds bound")
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://discord.fixture"+path, body)
	if err != nil {
		return err
	}
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := wire.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fixtureWireStatusError(response)
	}
	if output == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(response.Body, maximumFixtureWireBytes+1))
		return err
	}
	limited := io.LimitReader(response.Body, maximumFixtureWireBytes+1)
	decoder := json.NewDecoder(limited)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(output); err != nil {
		return fmt.Errorf("decode fixture response: %w", err)
	}
	var trailing json.RawMessage
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("fixture response contains trailing data")
	}
	return nil
}

func fixtureWireStatusError(response *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(response.Body, 1024))
	cause := fmt.Errorf("fixture provider status %d: %s", response.StatusCode, strings.TrimSpace(string(data)))
	outcome := EffectOutcomeUnknown
	if response.StatusCode >= http.StatusBadRequest && response.StatusCode < http.StatusInternalServerError {
		outcome = EffectDefiniteNoEffect
	}
	return &providerEffectError{outcome: outcome, cause: cause}
}

func (wire *fixtureWireProvider) runGateway(ctx context.Context, stream io.ReadCloser) {
	defer wire.eventEnd.Do(func() { close(wire.events) })
	for {
		if !wire.readEvents(ctx, stream) {
			return
		}
		wire.mu.Lock()
		wire.ready = false
		if wire.stream == stream {
			wire.stream = nil
		}
		closed := wire.closed
		wire.mu.Unlock()
		_ = stream.Close()
		if closed || ctx.Err() != nil {
			return
		}
		if !waitFixtureReconnect(ctx, 250*time.Millisecond) {
			return
		}
		for {
			response, err := wire.openGatewayStream(ctx)
			if err == nil {
				stream = response.Body
				if wire.installStream(stream) {
					break
				}
				_ = stream.Close()
				return
			}
			if !waitFixtureReconnect(ctx, 250*time.Millisecond) {
				return
			}
		}
	}
}

func (wire *fixtureWireProvider) readEvents(ctx context.Context, stream io.ReadCloser) bool {
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 4096), maximumFixtureEventBytes)
	for scanner.Scan() {
		var event Event
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&event); err != nil {
			return false
		}
		wire.mu.Lock()
		closed := wire.closed
		wire.mu.Unlock()
		if closed {
			return false
		}
		select {
		case wire.events <- event:
		case <-ctx.Done():
			return false
		}
	}
	return scanner.Err() == nil || ctx.Err() == nil
}

func waitFixtureReconnect(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
