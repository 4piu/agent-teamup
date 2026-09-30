package service

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/store"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

const deleteControlMaxBytes = 16 << 10

type deleteControlRequest struct {
	Action               string `json:"action"`
	ChannelID            string `json:"channel_id,omitempty"`
	LastAcceptedSequence int64  `json:"last_accepted_sequence,omitempty"`
	GuardID              string `json:"guard_id,omitempty"`
}

type deleteControlResponse struct {
	GuardID          string `json:"guard_id,omitempty"`
	DurableCursor    int64  `json:"durable_cursor,omitempty"`
	MessageWatermark int64  `json:"message_watermark,omitempty"`
	ErrorCode        string `json:"error_code,omitempty"`
}

func (control *controller) reconcileDeletedChannels(ctx context.Context, snapshot teamup.Snapshot) error {
	intents, err := control.state.ChannelDeleteIntents(ctx)
	if err != nil {
		return err
	}
	present := make(map[string]struct{}, len(snapshot.Channels))
	for _, raw := range snapshot.Channels {
		var channel struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &channel); err != nil || channel.ID == "" {
			return errors.New("invalid channel in Teamup snapshot")
		}
		present[channel.ID] = struct{}{}
	}
	for _, channelID := range intents {
		if _, exists := present[channelID]; !exists {
			if err := control.state.PurgeDeletedChannel(ctx, channelID); err != nil {
				return err
			}
		}
	}
	remaining, err := control.state.ChannelDeleteIntents(ctx)
	if err != nil {
		return err
	}
	control.deleteRecoveryPending.Store(len(remaining) != 0)
	return nil
}

func (control *controller) refreshDeleteRecovery(ctx context.Context) error {
	intents, err := control.state.ChannelDeleteIntents(ctx)
	if err != nil {
		return err
	}
	control.deleteRecoveryPending.Store(len(intents) != 0)
	control.refreshReady(ctx)
	return nil
}

func (control *controller) canPrepareDelete(ctx context.Context, channelID string) bool {
	if control.ready.Load() {
		return true
	}
	if !control.deleteRecoveryPending.Load() || !control.recoveryDone.Load() ||
		!control.discordReady.Load() || !control.streamReady.Load() {
		return false
	}
	intents, err := control.state.ChannelDeleteIntents(ctx)
	if err != nil {
		return false
	}
	for _, id := range intents {
		if id == channelID {
			return true // a retry can resolve this same unfinished deletion
		}
	}
	return false
}

func (control *controller) startDeleteControl(ctx context.Context, path string) error {
	if runtime.GOOS != "linux" {
		return errors.New("private channel deletion control requires Linux Unix credentials")
	}
	if !strings.HasPrefix(path, "@teamup-discord-delete-v1-") || len(path) > 100 {
		return errors.New("invalid private delete control address")
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	control.loops.Add(1)
	go func() {
		defer control.loops.Done()
		defer listener.Close()
		go func() { <-ctx.Done(); _ = listener.Close() }()
		for {
			connection, err := listener.Accept()
			if err != nil {
				if ctx.Err() == nil {
					control.fail(errors.New("private delete control listener ended"))
				}
				return
			}
			control.workers.Add(1)
			go func() {
				defer control.workers.Done()
				defer connection.Close()
				control.serveDeleteControl(connection)
			}()
		}
	}()
	return nil
}

func (control *controller) serveDeleteControl(connection net.Conn) {
	_ = connection.SetDeadline(time.Now().Add(10 * time.Second))
	if !deletePeerIsOwner(connection) {
		return
	}
	reader := io.LimitReader(connection, deleteControlMaxBytes+1)
	line, err := bufio.NewReader(reader).ReadBytes('\n')
	if err != nil || len(line) > deleteControlMaxBytes {
		return
	}
	var request deleteControlRequest
	if json.Unmarshal(line, &request) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	response := control.performDeleteControl(ctx, request)
	_ = json.NewEncoder(connection).Encode(response)
}

func (control *controller) performDeleteControl(ctx context.Context, request deleteControlRequest) deleteControlResponse {
	switch request.Action {
	case "prepare":
		if request.ChannelID == "" || request.LastAcceptedSequence < 0 || !control.canPrepareDelete(ctx, request.ChannelID) {
			return deleteControlResponse{ErrorCode: "unready"}
		}
		control.syncMu.Lock()
		cursor, watermark := control.durableCursor, control.messageWatermark
		control.syncMu.Unlock()
		if cursor < request.LastAcceptedSequence || watermark < request.LastAcceptedSequence {
			return deleteControlResponse{ErrorCode: "behind", DurableCursor: cursor, MessageWatermark: watermark}
		}
		for !control.outboundMu.TryLock() {
			if !waitContext(ctx, 10*time.Millisecond) {
				return deleteControlResponse{ErrorCode: "busy"}
			}
		}
		control.deleteMu.Lock()
		defer control.deleteMu.Unlock()
		if control.deleteGuardID != "" || !control.canPrepareDelete(ctx, request.ChannelID) {
			control.outboundMu.Unlock()
			return deleteControlResponse{ErrorCode: "busy"}
		}
		if err := control.state.PrepareChannelDelete(ctx, request.ChannelID, request.LastAcceptedSequence); err != nil {
			control.outboundMu.Unlock()
			if errors.Is(err, store.ErrChannelDeleteBusy) {
				return deleteControlResponse{ErrorCode: "busy"}
			}
			return deleteControlResponse{ErrorCode: "journal_error"}
		}
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			control.outboundMu.Unlock()
			return deleteControlResponse{ErrorCode: "internal"}
		}
		control.deleteGuardID, control.deleteChannelID = hex.EncodeToString(random[:]), request.ChannelID
		return deleteControlResponse{GuardID: control.deleteGuardID, DurableCursor: cursor, MessageWatermark: watermark}
	case "validate", "commit", "release", "release_after_commit":
		control.deleteMu.Lock()
		defer control.deleteMu.Unlock()
		if request.GuardID == "" || request.GuardID != control.deleteGuardID || request.ChannelID != control.deleteChannelID {
			return deleteControlResponse{ErrorCode: "stale_guard"}
		}
		if request.Action == "validate" {
			if !control.canPrepareDelete(ctx, request.ChannelID) {
				return deleteControlResponse{ErrorCode: "unready"}
			}
			return deleteControlResponse{GuardID: control.deleteGuardID}
		}
		if request.Action == "commit" {
			if err := control.state.PurgeDeletedChannel(ctx, request.ChannelID); err != nil {
				return deleteControlResponse{ErrorCode: "journal_error"}
			}
		}
		if request.Action == "release" {
			if err := control.state.ReleaseChannelDelete(ctx, request.ChannelID); err != nil {
				return deleteControlResponse{ErrorCode: "journal_error"}
			}
		}
		// A failed post-commit RPC must leave the intent durable. The core may
		// already have committed deletion; a later event or restart resolves it.
		control.deleteGuardID, control.deleteChannelID = "", ""
		control.outboundMu.Unlock()
		if request.Action == "release" {
			control.drainAfterDeleteAbort()
		}
		if err := control.refreshDeleteRecovery(ctx); err != nil {
			control.fail(errors.New("refresh bridge health after channel deletion"))
			if request.Action == "commit" {
				// The private purge already committed. A health-publication
				// failure must not falsely report that content survived.
				return deleteControlResponse{}
			}
			return deleteControlResponse{ErrorCode: "journal_error"}
		}
		return deleteControlResponse{}
	default:
		return deleteControlResponse{ErrorCode: "invalid_action"}
	}
}

func (control *controller) drainAfterDeleteAbort() {
	control.acceptMu.Lock()
	if control.closing {
		control.acceptMu.Unlock()
		return
	}
	control.workers.Add(1)
	control.acceptMu.Unlock()
	go func() {
		defer control.workers.Done()
		ctx := control.runCtx
		if ctx == nil {
			ctx = context.Background()
		}
		if err := control.recoverPendingInteractions(ctx); err != nil && ctx.Err() == nil {
			control.fail(errors.New("recover pending Discord input after aborted channel deletion"))
			return
		}
		if err := control.recoverPendingOutbounds(ctx); err != nil && ctx.Err() == nil {
			control.fail(errors.New("recover pending Discord output after aborted channel deletion"))
		}
	}()
}
