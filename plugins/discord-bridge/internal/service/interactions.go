package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/commands"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/discord"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/store"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

const interactionAcknowledgeTimeout = 2500 * time.Millisecond

type acknowledgedID struct {
	id        string
	expiresAt time.Time
}

func (control *controller) handleDiscord(ctx context.Context, event discord.Event) error {
	parsed, err := commands.Parse(event, control.scope)
	if errors.Is(err, commands.ErrUnauthorized) {
		return nil
	}
	ref := discord.InteractionRef{ID: event.ID, ApplicationID: event.ApplicationID, Token: event.Token}
	if err != nil {
		created, rememberErr := control.markAcknowledged(event.ID)
		if rememberErr != nil {
			control.fail(rememberErr)
			return nil
		}
		if !created {
			return nil
		}
		if responseErr := control.respondInitial(ctx, ref, commands.RenderError("The command fields are invalid.")); responseErr != nil {
			control.fail(errors.New("respond to configured Discord interaction"))
		}
		return nil
	}
	if !control.beginInteraction(event.ID) {
		return nil
	}
	alreadyAcknowledged := false
	if parsed.Command == discord.CommandSend {
		record, lookupErr := control.state.GetInteraction(ctx, event.ID)
		switch {
		case lookupErr == nil && (record.State == store.InteractionSucceeded || record.State == store.InteractionFailed):
			control.endInteraction(event.ID)
			responseCtx, responseCancel := context.WithTimeout(ctx, interactionAcknowledgeTimeout)
			_, responseErr := control.session.CompleteDeferredInteraction(responseCtx, ref, record.Result)
			responseCancel()
			if responseErr != nil {
				control.fail(errors.New("update replayed Discord interaction response"))
			}
			return nil
		case lookupErr == nil && record.State == store.InteractionPending:
			alreadyAcknowledged = true
		case lookupErr == nil:
			control.endInteraction(event.ID)
			return nil
		case !errors.Is(lookupErr, sql.ErrNoRows):
			control.endInteraction(event.ID)
			control.fail(errors.New("read Discord interaction journal"))
			return nil
		}
	}
	select {
	case control.interactionSlots <- struct{}{}:
	default:
		control.endInteraction(event.ID)
		if _, rememberErr := control.markAcknowledged(event.ID); rememberErr != nil {
			control.fail(rememberErr)
			return nil
		}
		if responseErr := control.respondInitial(ctx, ref, commands.RenderError("The bridge is busy. Try again shortly.")); responseErr != nil {
			control.fail(errors.New("respond to busy Discord interaction"))
		}
		return nil
	}
	if !alreadyAcknowledged {
		ackCtx, cancel := context.WithTimeout(ctx, interactionAcknowledgeTimeout)
		err = control.session.DeferInteraction(ackCtx, ref)
		cancel()
		if err != nil {
			<-control.interactionSlots
			control.endInteraction(event.ID)
			control.fail(errors.New("defer configured Discord interaction"))
			return nil
		}
	}
	control.acceptMu.Lock()
	if control.closing {
		control.acceptMu.Unlock()
		<-control.interactionSlots
		control.endInteraction(event.ID)
		return nil
	}
	control.workers.Add(1)
	control.acceptMu.Unlock()
	go func() {
		defer control.workers.Done()
		defer func() { <-control.interactionSlots }()
		defer control.endInteraction(event.ID)
		workCtx, workCancel := context.WithTimeout(ctx, control.options.InteractionTimeout)
		defer workCancel()
		result := control.executeCommand(workCtx, event, parsed)
		completeCtx, completeCancel := context.WithTimeout(ctx, interactionAcknowledgeTimeout)
		defer completeCancel()
		if _, completeErr := control.session.CompleteDeferredInteraction(completeCtx, ref, result); completeErr != nil {
			control.fail(errors.New("complete configured Discord interaction"))
		} else if parsed.Command != discord.CommandSend {
			if _, rememberErr := control.markAcknowledged(event.ID); rememberErr != nil {
				control.fail(rememberErr)
			}
		} else if _, lookupErr := control.state.GetInteraction(completeCtx, event.ID); errors.Is(lookupErr, sql.ErrNoRows) {
			if _, rememberErr := control.markAcknowledged(event.ID); rememberErr != nil {
				control.fail(rememberErr)
			}
		} else if lookupErr != nil {
			control.fail(errors.New("verify completed Discord interaction journal"))
		}
	}()
	return nil
}

func (control *controller) respondInitial(ctx context.Context, ref discord.InteractionRef, content string) error {
	responseCtx, cancel := context.WithTimeout(ctx, interactionAcknowledgeTimeout)
	defer cancel()
	return control.session.RespondInteraction(responseCtx, ref, content)
}

func (control *controller) beginInteraction(id string) bool {
	control.activeMu.Lock()
	defer control.activeMu.Unlock()
	control.pruneAcknowledgedLocked(time.Now())
	if _, exists := control.acknowledgedIDs[id]; exists {
		return false
	}
	if _, exists := control.activeInteractions[id]; exists {
		return false
	}
	control.activeInteractions[id] = struct{}{}
	return true
}

// markAcknowledged retains configured one-shot responses beyond Discord's
// interaction-token lifetime. It never evicts a still-authoritative entry.
func (control *controller) markAcknowledged(id string) (bool, error) {
	control.activeMu.Lock()
	defer control.activeMu.Unlock()
	now := time.Now()
	control.pruneAcknowledgedLocked(now)
	if _, exists := control.acknowledgedIDs[id]; exists {
		return false, nil
	}
	if len(control.acknowledgedIDs) >= maximumAcknowledgedIDs {
		return false, errors.New("Discord interaction deduplication capacity is exhausted")
	}
	expiresAt := now.Add(acknowledgedIDLifetime)
	control.acknowledgedIDs[id] = expiresAt
	control.acknowledgedOrder = append(control.acknowledgedOrder, acknowledgedID{id: id, expiresAt: expiresAt})
	return true, nil
}

func (control *controller) pruneAcknowledgedLocked(now time.Time) {
	for len(control.acknowledgedOrder) != 0 && !control.acknowledgedOrder[0].expiresAt.After(now) {
		oldest := control.acknowledgedOrder[0]
		control.acknowledgedOrder = control.acknowledgedOrder[1:]
		if expiry, exists := control.acknowledgedIDs[oldest.id]; exists && expiry.Equal(oldest.expiresAt) {
			delete(control.acknowledgedIDs, oldest.id)
		}
	}
}

func (control *controller) endInteraction(id string) {
	control.activeMu.Lock()
	delete(control.activeInteractions, id)
	control.activeMu.Unlock()
}

func (control *controller) executeCommand(ctx context.Context, event discord.Event, parsed commands.Parsed) string {
	switch parsed.Command {
	case discord.CommandSend:
		return control.executeSend(ctx, event, *parsed.Send)
	case discord.CommandStatus:
		return control.executeStatus(ctx)
	case discord.CommandRecent:
		return control.executeRecent(ctx, *parsed.Recent)
	default:
		return commands.RenderError("The command is not supported.")
	}
}

func (control *controller) refreshedRoom(ctx context.Context) (teamup.Snapshot, commands.Room, commands.Member, error) {
	snapshot, err := control.client.GetSnapshot(ctx)
	if err != nil {
		return teamup.Snapshot{}, commands.Room{}, commands.Member{}, err
	}
	if err := control.replaceSnapshot(snapshot); err != nil {
		return teamup.Snapshot{}, commands.Room{}, commands.Member{}, err
	}
	_, room, human := control.cachedRoom()
	return snapshot, room, human, nil
}

func (control *controller) executeSend(ctx context.Context, event discord.Event, options commands.SendOptions) string {
	_, room, _, err := control.refreshedRoom(ctx)
	if err != nil {
		return commands.RenderError("Teamup is temporarily unavailable.")
	}
	request, key, err := commands.BuildSend(event, options, room)
	if err != nil {
		return commands.RenderError(publicSendFailure(err))
	}
	body, err := json.Marshal(request)
	if err != nil {
		return commands.RenderError("The message request could not be prepared.")
	}
	digestBytes := sha256.Sum256(body)
	digest := hex.EncodeToString(digestBytes[:])
	input := store.InteractionInput{InteractionID: event.ID, RequestJSON: body, RequestDigest: digest, IdempotencyKey: key}
	record, claimed, err := control.state.ClaimInteraction(ctx, input)
	if err != nil {
		if errors.Is(err, store.ErrChannelDeleted) || errors.Is(err, store.ErrChannelDeleting) {
			return commands.RenderError("The selected Teamup channel is unavailable.")
		}
		return commands.RenderError("The interaction journal rejected the request.")
	}
	if !claimed {
		switch record.State {
		case store.InteractionSucceeded, store.InteractionFailed:
			return record.Result
		default:
			return commands.RenderError("This interaction is already being processed.")
		}
	}
	result, unconfirmed, settleErr := control.settleClaimedInteraction(ctx, record)
	if settleErr != nil {
		control.fail(settleErr)
		return commands.RenderError("The message result could not be recorded safely.")
	}
	if unconfirmed {
		return commands.RenderError("Teamup did not confirm the message. An exact replay remains safe.")
	}
	return result
}

func (control *controller) settleClaimedInteraction(ctx context.Context, record store.InteractionRecord) (string, bool, error) {
	for attempt := 0; attempt < 3; attempt++ {
		admission, sendErr := control.client.SendBridgeMessageJSON(ctx, record.IdempotencyKey, record.RequestJSON)
		if sendErr == nil {
			result := commands.RenderSendResult(admission)
			if err := control.state.CompleteInteraction(ctx, record.InteractionID, record.RequestDigest, store.InteractionSucceeded, admission.Message.ID, result, ""); err != nil {
				return "", false, errors.New("record committed Teamup interaction result")
			}
			return result, false, nil
		}
		var responseError *teamup.ResponseError
		if errors.As(sendErr, &responseError) {
			result := commands.RenderError("Teamup rejected the message.")
			if err := control.state.CompleteInteraction(ctx, record.InteractionID, record.RequestDigest, store.InteractionFailed, "", result, "teamup_rejected"); err != nil {
				return "", false, errors.New("record rejected Teamup interaction result")
			}
			return result, false, nil
		}
		if attempt < 2 && waitContext(ctx, time.Duration(attempt+1)*100*time.Millisecond) {
			continue
		}
		requeueCtx, requeueCancel := context.WithTimeout(context.Background(), 2*time.Second)
		requeueErr := control.state.RequeueInteraction(requeueCtx, record.InteractionID, record.RequestDigest)
		requeueCancel()
		if requeueErr != nil {
			return "", false, errors.New("requeue unconfirmed Teamup interaction")
		}
		return "", true, nil
	}
	return "", true, nil
}

func (control *controller) recoverPendingInteractions(ctx context.Context) error {
	for {
		pending, err := control.state.ListPendingInteractions(ctx, 100)
		if err != nil {
			return err
		}
		if len(pending) == 0 {
			return nil
		}
		for _, record := range pending {
			claimed, acquired, err := control.state.ClaimInteraction(ctx, store.InteractionInput{
				InteractionID: record.InteractionID, RequestJSON: record.RequestJSON,
				RequestDigest: record.RequestDigest, IdempotencyKey: record.IdempotencyKey,
			})
			if err != nil {
				return err
			}
			if !acquired {
				continue
			}
			_, unconfirmed, err := control.settleClaimedInteraction(ctx, claimed)
			if err != nil {
				return err
			}
			if unconfirmed {
				return errors.New("Teamup did not confirm a recovered Discord interaction")
			}
		}
	}
}

func publicSendFailure(err error) string {
	text := err.Error()
	switch {
	case strings.Contains(text, "offline agents"):
		return "The selected agent is offline. Discord does not create offline agent inbox messages."
	case strings.Contains(text, "method"):
		return "The selected delivery method is not currently valid for that agent."
	case strings.Contains(text, "human recipients"):
		return "Agent delivery options must be omitted for a human recipient."
	case strings.Contains(text, "channel"):
		return "The selected Teamup channel is unavailable."
	case strings.Contains(text, "recipient"):
		return "The selected Teamup recipient is unavailable."
	default:
		return "The message fields are not valid for the current room."
	}
}

func (control *controller) executeStatus(ctx context.Context) string {
	snapshot, room, human, err := control.refreshedRoom(ctx)
	if err != nil {
		return commands.RenderError("Teamup status is temporarily unavailable.")
	}
	agents := make([]commands.Member, 0, len(room.Members))
	for _, member := range room.Members {
		if member.Kind == "agent" && member.Status == "active" {
			agents = append(agents, member)
		}
	}
	return commands.RenderStatus(commands.StatusView{
		ProjectID: snapshot.Project.ProjectID, TeamupState: "ready", DiscordState: "connected",
		Human: human, Agents: agents,
	})
}

func (control *controller) executeRecent(ctx context.Context, options commands.RecentOptions) string {
	snapshot, room, human, err := control.refreshedRoom(ctx)
	if err != nil {
		return commands.RenderError("Recent Teamup messages are temporarily unavailable.")
	}
	query, err := commands.BuildRecentQuery(options, human.ID, snapshot.ThroughSequence)
	if err != nil {
		return commands.RenderError("The recent-message request is invalid.")
	}
	page, err := control.client.ListMessages(ctx, query)
	if err != nil {
		return commands.RenderError("Recent Teamup messages are temporarily unavailable.")
	}
	messages := append([]teamup.Message(nil), page.Messages...)
	for left, right := 0, len(messages)-1; left < right; left, right = left+1, right-1 {
		messages[left], messages[right] = messages[right], messages[left]
	}
	views := make([]commands.RecentMessage, 0, len(messages))
	for _, message := range messages {
		if !contains(message.RecipientMemberIDs, human.ID) || (options.ChannelID != "" && message.ChannelID != options.ChannelID) {
			return commands.RenderError("Teamup returned an inconsistent recent-message result.")
		}
		delivery, err := control.deliverySummary(ctx, message.ID)
		if err != nil {
			return commands.RenderError("Current delivery status is temporarily unavailable.")
		}
		view, err := makeMessageView(message, room, delivery)
		if err != nil {
			return commands.RenderError("Teamup returned an invalid message source.")
		}
		views = append(views, view)
	}
	return commands.RenderRecent(views)
}

func (control *controller) deliverySummary(ctx context.Context, messageID string) (string, error) {
	page, err := control.client.ListDeliveries(ctx, url.Values{"message_id": []string{messageID}, "limit": []string{"100"}})
	if err != nil {
		return "", err
	}
	if len(page.Deliveries) == 0 {
		return "none", nil
	}
	if page.NextAfterCreationSequence != nil {
		return "", errors.New("delivery summary exceeds its bounded page")
	}
	values := make([]string, 0, len(page.Deliveries))
	for _, delivery := range page.Deliveries {
		values = append(values, delivery.State)
	}
	sort.Strings(values)
	return strings.Join(values, ", "), nil
}

func makeMessageView(message teamup.Message, room commands.Room, delivery string) (commands.RecentMessage, error) {
	sender := room.Members[message.SenderMemberID].DisplayName
	channel := room.Channels[message.ChannelID].Name
	recipients := make([]string, 0, len(message.RecipientMemberIDs))
	for _, id := range message.RecipientMemberIDs {
		label := room.Members[id].DisplayName
		if label == "" {
			label = id
		}
		recipients = append(recipients, label)
	}
	var source struct {
		Kind           string `json:"kind"`
		ExternalSystem string `json:"external_system"`
	}
	if len(message.Source) != 0 && string(message.Source) != "null" {
		if json.Unmarshal(message.Source, &source) != nil || source.Kind != "bridge" || source.ExternalSystem == "" {
			return commands.RecentMessage{}, errors.New("invalid Teamup message source")
		}
	}
	sourceLabel := source.Kind
	if source.ExternalSystem != "" {
		sourceLabel = source.ExternalSystem + " bridge"
	}
	return commands.RecentMessage{Message: message, SenderLabel: sender, ChannelLabel: channel,
		RecipientText: strings.Join(recipients, ", "), SourceLabel: sourceLabel, DeliveryState: delivery}, nil
}

func waitContext(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func sequenceQuery(after int64) url.Values {
	return url.Values{"after_sequence": []string{strconv.FormatInt(after, 10)}, "limit": []string{"100"}}
}
