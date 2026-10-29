package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/commands"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/store"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

type fatalControllerError struct{ cause error }

func (failure *fatalControllerError) Error() string { return failure.cause.Error() }
func (failure *fatalControllerError) Unwrap() error { return failure.cause }

func fatal(err error) error {
	if err == nil {
		return nil
	}
	return &fatalControllerError{cause: err}
}

func (control *controller) runEvents(ctx context.Context) {
	backoff := control.options.ReconnectInitial
	for {
		control.syncMu.Lock()
		cursor := control.durableCursor
		control.syncMu.Unlock()
		err := control.client.StreamEvents(ctx, cursor, control.handleTeamupEvent)
		if ctx.Err() != nil {
			return
		}
		control.streamReady.Store(false)
		control.refreshReady(ctx)
		var terminal *fatalControllerError
		if errors.As(err, &terminal) {
			control.fail(fmt.Errorf("Teamup event loop: %w", terminal.cause))
			return
		}
		var response *teamup.ResponseError
		if errors.As(err, &response) && response.Code == "cursor_expired" {
			if recoveryErr := control.recoverExpiredCursor(ctx); recoveryErr != nil {
				var recoveryTerminal *fatalControllerError
				if errors.As(recoveryErr, &recoveryTerminal) {
					control.fail(fmt.Errorf("recover expired Teamup cursor: %w", recoveryTerminal.cause))
					return
				}
			} else {
				backoff = control.options.ReconnectInitial
				continue
			}
		}
		if !waitContext(ctx, backoff) {
			return
		}
		backoff *= 2
		if backoff > control.options.ReconnectMaximum {
			backoff = control.options.ReconnectMaximum
		}
	}
}

func (control *controller) handleTeamupEvent(ctx context.Context, event teamup.Event) error {
	switch event.Type {
	case "live.snapshot":
		if event.ID != "" {
			return fatal(errors.New("live snapshot carried a durable ID"))
		}
		control.cacheMu.RLock()
		snapshot := control.snapshot
		control.cacheMu.RUnlock()
		snapshot.Live = append(json.RawMessage(nil), event.Data...)
		if err := control.replaceSnapshot(snapshot); err != nil {
			return fatal(err)
		}
		control.streamReady.Store(true)
		control.refreshReady(ctx)
		return nil
	case "live.member":
		if event.ID != "" {
			return fatal(errors.New("live member update carried a durable ID"))
		}
		var update struct {
			MemberID string `json:"member_id"`
			Online   bool   `json:"online"`
		}
		if json.Unmarshal(event.Data, &update) != nil || update.MemberID == "" {
			return fatal(errors.New("invalid live member update"))
		}
		snapshot, err := control.client.GetSnapshot(ctx)
		if err != nil {
			return err
		}
		if err := control.replaceSnapshot(snapshot); err != nil {
			return fatal(err)
		}
		return nil
	case "live.runtime":
		if event.ID != "" {
			return fatal(errors.New("live runtime update carried a durable ID"))
		}
		var runtime struct {
			State           string `json:"state"`
			IdleGraceActive bool   `json:"idle_grace_active"`
		}
		if json.Unmarshal(event.Data, &runtime) != nil || (runtime.State != "ready" && runtime.State != "stopping") {
			return fatal(errors.New("invalid live runtime update"))
		}
		return nil
	case "durable.event":
		sequence, err := durableSequence(event.ID)
		if err != nil {
			return fatal(err)
		}
		var durable struct {
			Sequence     int64  `json:"sequence"`
			EventType    string `json:"event_type"`
			ResourceType string `json:"resource_type"`
			ResourceID   string `json:"resource_id"`
		}
		if json.Unmarshal(event.Data, &durable) != nil || durable.Sequence != sequence {
			return fatal(errors.New("durable event ID and data do not match"))
		}
		return control.advanceDurable(ctx, sequence, durable.EventType, durable.ResourceType, durable.ResourceID)
	case "durable.cursor":
		sequence, err := durableSequence(event.ID)
		if err != nil {
			return fatal(err)
		}
		var cursor struct {
			ThroughSequence int64 `json:"through_sequence"`
		}
		if json.Unmarshal(event.Data, &cursor) != nil || cursor.ThroughSequence != sequence {
			return fatal(errors.New("durable cursor ID and data do not match"))
		}
		return control.advanceDurable(ctx, sequence, "", "", "")
	default:
		return fatal(errors.New("unknown Teamup stream event"))
	}
}

func durableSequence(value string) (int64, error) {
	sequence, err := strconv.ParseInt(value, 10, 64)
	if err != nil || sequence < 1 || strconv.FormatInt(sequence, 10) != value {
		return 0, errors.New("invalid Teamup durable event ID")
	}
	return sequence, nil
}

func (control *controller) advanceDurable(ctx context.Context, sequence int64, eventType, resourceType, resourceID string) error {
	control.syncMu.Lock()
	defer control.syncMu.Unlock()
	if sequence <= control.durableCursor {
		return nil
	}
	watermark := control.messageWatermark
	if eventType == "message.accepted" {
		if resourceType != "message" || resourceID == "" {
			return fatal(errors.New("message event has an invalid resource"))
		}
		message, err := control.client.GetMessage(ctx, resourceID)
		if err != nil {
			return err
		}
		snapshot, room, human, err := control.refreshedRoom(ctx)
		if err != nil {
			return err
		}
		_ = snapshot
		if err := control.processMessage(ctx, message, room, human); err != nil {
			return err
		}
		if message.AcceptedSequence > watermark {
			watermark = message.AcceptedSequence
		}
	}
	if eventType == "channel.deleted" {
		if resourceType != "channel" || resourceID == "" {
			return fatal(errors.New("channel deletion event has an invalid resource"))
		}
		if err := control.state.PurgeDeletedChannel(ctx, resourceID); err != nil {
			return fatal(fmt.Errorf("purge deleted channel bridge journal: %w", err))
		}
		if err := control.refreshDeleteRecovery(ctx); err != nil {
			return fatal(err)
		}
	}
	if err := control.state.SaveSyncState(ctx, sequence, watermark); err != nil {
		return fatal(fmt.Errorf("persist bridge synchronization state: %w", err))
	}
	control.durableCursor, control.messageWatermark = sequence, watermark
	return nil
}

func (control *controller) recoverPendingOutbounds(ctx context.Context) error {
	for {
		pending, err := control.state.ListPendingOutbounds(ctx, 100)
		if err != nil {
			return fatal(err)
		}
		if len(pending) == 0 {
			return nil
		}
		for _, record := range pending {
			if err := control.sendPendingOutbound(ctx, record.TeamupMessageID); err != nil {
				return err
			}
		}
	}
}

func (control *controller) recoverHistory(ctx context.Context, _ teamup.Snapshot) error {
	control.syncMu.Lock()
	after := control.messageWatermark
	cursor := control.durableCursor
	control.syncMu.Unlock()
	_, room, human := control.cachedRoom()
	for {
		page, err := control.client.ListMessages(ctx, sequenceQuery(after))
		if err != nil {
			return err
		}
		prior := after
		for _, message := range page.Messages {
			if message.AcceptedSequence <= after {
				return fatal(errors.New("Teamup history did not advance monotonically"))
			}
			if err := control.processMessage(ctx, message, room, human); err != nil {
				return err
			}
			after = message.AcceptedSequence
			if err := control.state.SaveSyncState(ctx, cursor, after); err != nil {
				return fatal(err)
			}
			control.syncMu.Lock()
			control.messageWatermark = after
			control.syncMu.Unlock()
		}
		if !page.HasMore {
			return nil
		}
		if after == prior {
			return fatal(errors.New("Teamup history pagination made no progress"))
		}
	}
}

func (control *controller) recoverExpiredCursor(ctx context.Context) error {
	snapshot, err := control.client.GetSnapshot(ctx)
	if err != nil {
		return err
	}
	if err := control.replaceSnapshot(snapshot); err != nil {
		return fatal(err)
	}
	if err := control.reconcileDeletedChannels(ctx, snapshot); err != nil {
		return fatal(err)
	}
	if err := control.recoverHistory(ctx, snapshot); err != nil {
		return err
	}
	control.syncMu.Lock()
	defer control.syncMu.Unlock()
	if err := control.state.SaveSyncState(ctx, snapshot.ThroughSequence, control.messageWatermark); err != nil {
		return fatal(err)
	}
	control.durableCursor = snapshot.ThroughSequence
	return nil
}

func (control *controller) processMessage(ctx context.Context, message teamup.Message, room commands.Room, human commands.Member) error {
	if message.AcceptedSequence < 1 || message.ID == "" {
		return fatal(errors.New("invalid Teamup message projection"))
	}
	if !contains(message.RecipientMemberIDs, human.ID) {
		return nil
	}
	view, err := makeMessageView(message, room, "")
	if err != nil {
		return fatal(err)
	}
	payload := commands.RenderOutbound(view)
	nonce := outboundNonce(room.ProjectID, message.ID)
	control.outboundMu.Lock()
	defer control.outboundMu.Unlock()
	record, _, err := control.state.EnsureOutbound(ctx, store.OutboundInput{
		TeamupMessageID: message.ID, ChannelID: message.ChannelID,
		AcceptedSequence: message.AcceptedSequence, Payload: payload, Nonce: nonce,
	})
	if err != nil {
		if errors.Is(err, store.ErrChannelDeleted) {
			return nil // stale buffered event after the channel was removed
		}
		return fatal(err)
	}
	switch record.State {
	case store.OutboundSucceeded, store.OutboundOutcomeUnknown, store.OutboundFailed:
		return nil
	case store.OutboundPending:
		return control.sendPendingOutboundLocked(ctx, message.ID)
	default:
		return fatal(errors.New("Discord output is already executing without a local owner"))
	}
}

func (control *controller) sendPendingOutbound(ctx context.Context, messageID string) error {
	control.outboundMu.Lock()
	defer control.outboundMu.Unlock()
	return control.sendPendingOutboundLocked(ctx, messageID)
}

func (control *controller) sendPendingOutboundLocked(ctx context.Context, messageID string) error {
	record, claimed, err := control.state.ClaimOutbound(ctx, messageID)
	if err != nil {
		if errors.Is(err, store.ErrChannelDeleting) || errors.Is(err, store.ErrChannelDeleted) {
			return nil // unresolved delete intent or completed local wipe
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil // channel cleanup removed a fetched pending journal row
		}
		return fatal(err)
	}
	if !claimed {
		switch record.State {
		case store.OutboundSucceeded, store.OutboundOutcomeUnknown, store.OutboundFailed:
			return nil
		default:
			return fatal(errors.New("Discord output could not be claimed safely"))
		}
	}
	providerID, sendErr := control.session.SendChannelMessage(ctx, discord.OutboundMessage{Content: record.Payload, Nonce: record.Nonce})
	if sendErr != nil {
		state := store.OutboundOutcomeUnknown
		failure := "Discord response was not confirmed"
		if discord.EffectOutcomeOf(sendErr) == discord.EffectDefiniteNoEffect {
			state = store.OutboundFailed
			failure = "Discord rejected the message before creation"
		}
		if err := control.state.CompleteOutbound(ctx, messageID, state, "", failure); err != nil {
			return fatal(err)
		}
		return nil
	}
	if err := control.state.CompleteOutbound(ctx, messageID, store.OutboundSucceeded, providerID, ""); err != nil {
		return fatal(err)
	}
	return nil
}

func outboundNonce(projectID, messageID string) string {
	digest := sha256.Sum256([]byte(projectID + "\x00" + messageID))
	return "tu_" + hex.EncodeToString(digest[:])[:22]
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
