package plugins

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
)

const discordBridgePluginID = "teamup.discord-bridge"

type bridgeDeleteRequest struct {
	Action               string `json:"action"`
	ChannelID            string `json:"channel_id,omitempty"`
	LastAcceptedSequence int64  `json:"last_accepted_sequence,omitempty"`
	GuardID              string `json:"guard_id,omitempty"`
}

type bridgeDeleteResponse struct {
	GuardID          string `json:"guard_id,omitempty"`
	DurableCursor    int64  `json:"durable_cursor,omitempty"`
	MessageWatermark int64  `json:"message_watermark,omitempty"`
	ErrorCode        string `json:"error_code,omitempty"`
}

type noBridgeDeleteGuard struct{}

func (noBridgeDeleteGuard) Validate(context.Context) error { return nil }
func (noBridgeDeleteGuard) Commit(context.Context) error   { return nil }
func (noBridgeDeleteGuard) Release()                       {}

// PrepareChannelDelete is the only first-party bridge deletion barrier. A
// registered plugin with no project enablement cannot have a project journal;
// a previously enabled but disabled/unready bridge is conservatively busy.
func (host *Host) PrepareChannelDelete(ctx context.Context, channelID string, lastSequence int64, _ []string) (chat.ChannelDeleteGuard, error) {
	status, err := host.repository.Status(ctx, discordBridgePluginID)
	if errors.Is(err, ErrEnablementNotFound) || (err == nil && status.ServiceID == "") {
		return noBridgeDeleteGuard{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect Discord bridge: %w", err)
	}
	if !status.Enabled {
		return nil, fmt.Errorf("%w: Discord bridge is disabled", chat.ErrChannelBusy)
	}
	host.mu.Lock()
	process := host.processes[discordBridgePluginID]
	if process == nil || process.state != RuntimeRunning || process.serviceID != status.ServiceID || process.controlSocketPath == "" {
		host.mu.Unlock()
		return nil, fmt.Errorf("%w: Discord bridge is not running", chat.ErrChannelBusy)
	}
	path := process.controlSocketPath
	host.mu.Unlock()
	response, err := callBridgeDelete(ctx, path, bridgeDeleteRequest{
		Action: "prepare", ChannelID: channelID, LastAcceptedSequence: lastSequence,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: Discord bridge delete preparation: %v", chat.ErrChannelBusy, err)
	}
	if response.ErrorCode != "" || response.GuardID == "" ||
		response.DurableCursor < lastSequence || response.MessageWatermark < lastSequence {
		return nil, fmt.Errorf("%w: Discord bridge is not quiescent (%s)", chat.ErrChannelBusy, response.ErrorCode)
	}
	return &discordDeleteGuard{host: host, process: process, path: path,
		channelID: channelID, guardID: response.GuardID}, nil
}

type discordDeleteGuard struct {
	host      *Host
	process   *ownedProcess
	path      string
	channelID string
	guardID   string
	mu        sync.Mutex
	committed bool
	released  bool
}

func (guard *discordDeleteGuard) Validate(ctx context.Context) error {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if guard.released {
		return chat.ErrChannelBusy
	}
	guard.host.mu.Lock()
	current := guard.host.processes[discordBridgePluginID] == guard.process && guard.process.state == RuntimeRunning
	guard.host.mu.Unlock()
	if !current {
		return fmt.Errorf("%w: Discord bridge generation changed", chat.ErrChannelBusy)
	}
	response, err := callBridgeDelete(ctx, guard.path, bridgeDeleteRequest{
		Action: "validate", ChannelID: guard.channelID, GuardID: guard.guardID,
	})
	if err != nil || response.ErrorCode != "" || response.GuardID != guard.guardID {
		return fmt.Errorf("%w: Discord bridge deletion guard is unavailable", chat.ErrChannelBusy)
	}
	return nil
}

func (guard *discordDeleteGuard) Commit(ctx context.Context) error {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	guard.committed = true // an uncertain RPC must retain the recovery intent
	response, err := callBridgeDelete(ctx, guard.path, bridgeDeleteRequest{
		Action: "commit", ChannelID: guard.channelID, GuardID: guard.guardID,
	})
	if err != nil || response.ErrorCode != "" {
		return errors.New("Discord bridge private journal cleanup is pending recovery")
	}
	return nil
}

func (guard *discordDeleteGuard) Release() {
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if guard.released {
		return
	}
	guard.released = true
	action := "release"
	if guard.committed {
		action = "release_after_commit"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = callBridgeDelete(ctx, guard.path, bridgeDeleteRequest{
		Action: action, ChannelID: guard.channelID, GuardID: guard.guardID,
	})
}

func callBridgeDelete(ctx context.Context, path string, request bridgeDeleteRequest) (bridgeDeleteResponse, error) {
	connection, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return bridgeDeleteResponse{}, err
	}
	defer connection.Close()
	deadline := time.Now().Add(5 * time.Second)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	_ = connection.SetDeadline(deadline)
	if err := json.NewEncoder(connection).Encode(request); err != nil {
		return bridgeDeleteResponse{}, err
	}
	var response bridgeDeleteResponse
	if err := json.NewDecoder(bufio.NewReaderSize(connection, 16<<10)).Decode(&response); err != nil {
		return bridgeDeleteResponse{}, err
	}
	return response, nil
}
