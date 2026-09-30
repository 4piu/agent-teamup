package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/commands"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/store"
	"github.com/4piu/agent-teamup/plugins/discord-bridge/internal/teamup"
)

const deleteTestNonce = "tu_0000000000000000000000"

func seedDeleteJournal(t *testing.T, state *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := state.EnsureOutbound(ctx, store.OutboundInput{
		TeamupMessageID: testMessage, ChannelID: testChannel, AcceptedSequence: 7,
		Payload: "private outbound content", Nonce: deleteTestNonce,
	}); err != nil {
		t.Fatal(err)
	}
	request := []byte(`{"channel_id":"` + testChannel + `","content":{"text":"private inbound content"}}`)
	digest := sha256.Sum256(request)
	input := store.InteractionInput{InteractionID: "123", RequestJSON: request,
		RequestDigest: hex.EncodeToString(digest[:]), IdempotencyKey: "discord.123"}
	if _, _, err := state.ClaimInteraction(ctx, input); err != nil {
		t.Fatal(err)
	}
	if err := state.RequeueInteraction(ctx, input.InteractionID, input.RequestDigest); err != nil {
		t.Fatal(err)
	}
}

func readyDeleteController(state *store.Store) *controller {
	control := &controller{state: state, client: &fakeCore{}, durableCursor: 7, messageWatermark: 7, readySignal: make(chan struct{})}
	control.ready.Store(true)
	return control
}

func TestDeleteControlAbortPreservesJournal(t *testing.T) {
	state := openState(t)
	seedDeleteJournal(t, state)
	control := readyDeleteController(state)
	ctx := context.Background()
	prepared := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "prepare", ChannelID: testChannel, LastAcceptedSequence: 7,
	})
	if prepared.ErrorCode != "" || prepared.GuardID == "" {
		t.Fatalf("prepare = %#v", prepared)
	}
	if validated := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "validate", ChannelID: testChannel, GuardID: prepared.GuardID,
	}); validated.ErrorCode != "" {
		t.Fatalf("validate = %#v", validated)
	}
	control.acceptMu.Lock()
	control.closing = true // isolate rollback persistence from the async drain
	control.acceptMu.Unlock()
	if released := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "release", ChannelID: testChannel, GuardID: prepared.GuardID,
	}); released.ErrorCode != "" {
		t.Fatalf("release = %#v", released)
	}
	if outbound, err := state.GetOutbound(ctx, testMessage); err != nil || outbound.State != store.OutboundPending || outbound.Payload == "" {
		t.Fatalf("abort changed outbound: %#v, %v", outbound, err)
	}
	if interaction, err := state.GetInteraction(ctx, "123"); err != nil || interaction.State != store.InteractionPending || len(interaction.RequestJSON) == 0 {
		t.Fatalf("abort changed inbound: %#v, %v", interaction, err)
	}
	if intents, err := state.ChannelDeleteIntents(ctx); err != nil || len(intents) != 0 {
		t.Fatalf("abort retained intent: %#v, %v", intents, err)
	}
}

func TestDeleteControlCommitPurgesAndRestartReconciles(t *testing.T) {
	ctx := context.Background()
	state := openState(t)
	seedDeleteJournal(t, state)
	control := readyDeleteController(state)
	prepared := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "prepare", ChannelID: testChannel, LastAcceptedSequence: 7,
	})
	if prepared.ErrorCode != "" {
		t.Fatalf("prepare = %#v", prepared)
	}
	// Core commits deletion before asking the bridge to purge private copies.
	if committed := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "commit", ChannelID: testChannel, GuardID: prepared.GuardID,
	}); committed.ErrorCode != "" {
		t.Fatalf("commit = %#v", committed)
	}
	if _, err := state.GetOutbound(ctx, testMessage); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("outbound content survived commit: %v", err)
	}
	if _, err := state.GetInteraction(ctx, "123"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("interaction content survived commit: %v", err)
	}
	snapshot := validSnapshot(true, 8)
	room, err := commands.RoomFromSnapshot(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	human := room.Members[testHuman]
	message := teamup.Message{ID: testMessage, AcceptedSequence: 7, ChannelID: testChannel,
		SenderMemberID: testAgent, RecipientMemberIDs: []string{testHuman},
		Content: teamup.Content{Format: "plain_text", Text: "stale payload"}, Importance: "normal"}
	if err := (&controller{state: state}).processMessage(ctx, message, room, human); err != nil {
		t.Fatalf("stale buffered message was not skipped: %v", err)
	}
	if _, err := state.GetOutbound(ctx, testMessage); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale buffered message recreated outbound: %v", err)
	}
	request := []byte(`{"channel_id":"` + testChannel + `","content":{"text":"late request"}}`)
	digest := sha256.Sum256(request)
	if _, _, err := state.ClaimInteraction(ctx, store.InteractionInput{
		InteractionID: "124", RequestJSON: request, RequestDigest: hex.EncodeToString(digest[:]),
		IdempotencyKey: "discord.124",
	}); !errors.Is(err, store.ErrChannelDeleted) {
		t.Fatalf("deleted channel admitted late interaction: %v", err)
	}

	// A separate fixture simulates a crash before the post-commit purge RPC.
	state = openState(t)
	seedDeleteJournal(t, state)
	crashed := readyDeleteController(state)
	prepared = crashed.performDeleteControl(ctx, deleteControlRequest{
		Action: "prepare", ChannelID: testChannel, LastAcceptedSequence: 7,
	})
	if prepared.ErrorCode != "" {
		t.Fatalf("second prepare = %#v", prepared)
	}
	// No commit RPC arrives; the next bridge generation observes that core's
	// snapshot no longer contains the channel and resolves the durable intent.
	snapshot = validSnapshot(true, 8)
	snapshot.Channels = []json.RawMessage{}
	if err := (&controller{state: state}).reconcileDeletedChannels(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err := state.GetOutbound(ctx, testMessage); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("outbound content survived restart reconciliation: %v", err)
	}
}

func TestPrivateDeleteControlSocketUsesRealJournal(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("private bridge control uses Linux peer credentials")
	}
	state := openState(t)
	seedDeleteJournal(t, state)
	control := readyDeleteController(state)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := fmt.Sprintf("@teamup-discord-delete-v1-u%d-test-%d", os.Geteuid(), time.Now().UnixNano())
	if err := control.startDeleteControl(ctx, path); err != nil {
		t.Fatal(err)
	}
	call := func(request deleteControlRequest) deleteControlResponse {
		t.Helper()
		connection, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer connection.Close()
		_ = connection.SetDeadline(time.Now().Add(time.Second))
		if err := json.NewEncoder(connection).Encode(request); err != nil {
			t.Fatal(err)
		}
		var response deleteControlResponse
		if err := json.NewDecoder(connection).Decode(&response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	prepared := call(deleteControlRequest{Action: "prepare", ChannelID: testChannel, LastAcceptedSequence: 7})
	if prepared.ErrorCode != "" || prepared.GuardID == "" {
		t.Fatalf("prepare over socket = %#v", prepared)
	}
	if validated := call(deleteControlRequest{Action: "validate", ChannelID: testChannel,
		GuardID: prepared.GuardID}); validated.ErrorCode != "" {
		t.Fatalf("validate over socket = %#v", validated)
	}
	if committed := call(deleteControlRequest{Action: "commit", ChannelID: testChannel,
		GuardID: prepared.GuardID}); committed.ErrorCode != "" {
		t.Fatalf("commit over socket = %#v", committed)
	}
	if _, err := state.GetOutbound(context.Background(), testMessage); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("socket commit retained content: %v", err)
	}
	cancel()
	control.loops.Wait()
	control.workers.Wait()
}

func TestUnresolvedDeleteIntentIsUnreadyButSameChannelRetryWorks(t *testing.T) {
	state := openState(t)
	seedDeleteJournal(t, state)
	ctx := context.Background()
	if err := state.PrepareChannelDelete(ctx, testChannel, 7); err != nil {
		t.Fatal(err)
	}
	control := &controller{state: state, client: &fakeCore{}, durableCursor: 7, messageWatermark: 7, readySignal: make(chan struct{})}
	control.recoveryDone.Store(true)
	control.discordReady.Store(true)
	control.streamReady.Store(true)
	if err := control.reconcileDeletedChannels(ctx, validSnapshot(true, 7)); err != nil {
		t.Fatal(err)
	}
	control.refreshReady(ctx)
	if control.ready.Load() || !control.deleteRecoveryPending.Load() {
		t.Fatal("unresolved deletion intent was reported ready")
	}
	if other := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "prepare", ChannelID: "chn_00000000000000000000000001", LastAcceptedSequence: 7,
	}); other.ErrorCode != "unready" {
		t.Fatalf("unrelated delete prepared during recovery: %#v", other)
	}
	prepared := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "prepare", ChannelID: testChannel, LastAcceptedSequence: 7,
	})
	if prepared.ErrorCode != "" || prepared.GuardID == "" {
		t.Fatalf("same-channel retry unavailable: %#v", prepared)
	}
	if validated := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "validate", ChannelID: testChannel, GuardID: prepared.GuardID,
	}); validated.ErrorCode != "" {
		t.Fatalf("same-channel retry validation = %#v", validated)
	}
	if committed := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "commit", ChannelID: testChannel, GuardID: prepared.GuardID,
	}); committed.ErrorCode != "" {
		t.Fatalf("same-channel retry cleanup = %#v", committed)
	}
	if !control.ready.Load() || control.deleteRecoveryPending.Load() {
		t.Fatal("resolved deletion intent did not restore bridge readiness")
	}
}

func TestRecoverHistoryWithDeleteIntentDoesNotSendOrLosePendingWork(t *testing.T) {
	ctx := context.Background()
	state := openState(t)
	if err := state.PrepareChannelDelete(ctx, testChannel, 7); err != nil {
		t.Fatal(err)
	}
	snapshot := validSnapshot(true, 7)
	message := teamup.Message{ID: testMessage, AcceptedSequence: 7, ChannelID: testChannel,
		SenderMemberID: testAgent, RecipientMemberIDs: []string{testHuman},
		Content: teamup.Content{Format: "plain_text", Text: "unsettled channel work"}, Importance: "normal"}
	core := &fakeCore{snapshot: snapshot, messages: []teamup.Message{message}}
	provider := &fakeDiscord{}
	control := &controller{client: core, state: state, session: &fakeDiscordSession{owner: provider}}
	if err := control.replaceSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	if err := control.recoverHistory(ctx, snapshot); err != nil {
		t.Fatalf("recover with unresolved intent: %v", err)
	}
	provider.mu.Lock()
	sent := len(provider.outbound)
	provider.mu.Unlock()
	if sent != 0 {
		t.Fatalf("unresolved intent caused %d Discord sends", sent)
	}
	if pending, err := state.GetOutbound(ctx, testMessage); err != nil || pending.State != store.OutboundPending {
		t.Fatalf("unsettled outbound was lost: %#v, %v", pending, err)
	}
	if err := state.ReleaseChannelDelete(ctx, testChannel); err != nil {
		t.Fatal(err)
	}
	if err := control.recoverPendingOutbounds(ctx); err != nil {
		t.Fatalf("recover after aborted deletion: %v", err)
	}
	provider.mu.Lock()
	sent = len(provider.outbound)
	provider.mu.Unlock()
	if sent != 1 {
		t.Fatalf("aborted deletion did not release pending work: %d sends", sent)
	}
}

func TestDeleteAbortAutomaticallyDrainsPendingOutbound(t *testing.T) {
	ctx := context.Background()
	state := openState(t)
	if _, _, err := state.EnsureOutbound(ctx, store.OutboundInput{
		TeamupMessageID: testMessage, ChannelID: testChannel, AcceptedSequence: 7,
		Payload: "deliver after abort", Nonce: deleteTestNonce,
	}); err != nil {
		t.Fatal(err)
	}
	provider := &fakeDiscord{}
	control := readyDeleteController(state)
	control.session = &fakeDiscordSession{owner: provider}
	prepared := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "prepare", ChannelID: testChannel, LastAcceptedSequence: 7,
	})
	if prepared.ErrorCode != "" {
		t.Fatalf("prepare = %#v", prepared)
	}
	if released := control.performDeleteControl(ctx, deleteControlRequest{
		Action: "release", ChannelID: testChannel, GuardID: prepared.GuardID,
	}); released.ErrorCode != "" {
		t.Fatalf("release = %#v", released)
	}
	control.workers.Wait()
	record, err := state.GetOutbound(ctx, testMessage)
	if err != nil || record.State != store.OutboundSucceeded {
		t.Fatalf("pending work stranded after abort: %#v, %v", record, err)
	}
	provider.mu.Lock()
	sends := len(provider.outbound)
	provider.mu.Unlock()
	if sends != 1 {
		t.Fatalf("outbound sends after abort = %d, want one", sends)
	}
}
