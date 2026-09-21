package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"
)

const (
	testMessageA = "msg_00000000000000000000000000"
	testMessageB = "msg_00000000000000000000000001"
	testNonceA   = "tu_0000000000000000000000"
	testNonceB   = "tu_0000000000000000000001"
)

func openJournalStore(t *testing.T) (*Store, string) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := Open(context.Background(), directory, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	return state, directory
}

func interactionInput(id, request string) InteractionInput {
	digest := sha256.Sum256([]byte(request))
	return InteractionInput{
		InteractionID: id, RequestJSON: []byte(request), RequestDigest: hex.EncodeToString(digest[:]),
		IdempotencyKey: "discord." + id,
	}
}

func TestInteractionJournalSerializesAndReplays(t *testing.T) {
	ctx := context.Background()
	state, _ := openJournalStore(t)
	input := interactionInput("123", `{"channel_id":"chn_global","content":"hello"}`)

	const callers = 12
	var wait sync.WaitGroup
	wait.Add(callers)
	claimed := make(chan bool, callers)
	errorsSeen := make(chan error, callers)
	for range callers {
		go func() {
			defer wait.Done()
			_, won, err := state.ClaimInteraction(ctx, input)
			claimed <- won
			errorsSeen <- err
		}()
	}
	wait.Wait()
	close(claimed)
	close(errorsSeen)
	winners := 0
	for won := range claimed {
		if won {
			winners++
		}
	}
	for err := range errorsSeen {
		if err != nil {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("claims won = %d", winners)
	}
	if err := state.CompleteInteraction(ctx, input.InteractionID, input.RequestDigest,
		InteractionSucceeded, testMessageA, "sent "+testMessageA, ""); err != nil {
		t.Fatal(err)
	}
	record, won, err := state.ClaimInteraction(ctx, input)
	if err != nil || won || record.State != InteractionSucceeded || record.TeamupMessageID != testMessageA || record.Result == "" {
		t.Fatalf("replay = %#v, claimed=%v, err=%v", record, won, err)
	}
	if err := state.CompleteInteraction(ctx, input.InteractionID, input.RequestDigest,
		InteractionSucceeded, testMessageA, "again", ""); err == nil {
		t.Fatal("terminal interaction was completed twice")
	}

	conflict := interactionInput(input.InteractionID, `{"channel_id":"different"}`)
	if _, _, err := state.ClaimInteraction(ctx, conflict); err == nil || !strings.Contains(err.Error(), "different Teamup request") {
		t.Fatalf("conflict error = %v", err)
	}
}

func TestInteractionRetryAndFailureTransitions(t *testing.T) {
	ctx := context.Background()
	state, _ := openJournalStore(t)
	input := interactionInput("124", `{"request":"bounded"}`)
	if _, claimed, err := state.ClaimInteraction(ctx, input); err != nil || !claimed {
		t.Fatalf("initial claim = %v, %v", claimed, err)
	}
	if err := state.RequeueInteraction(ctx, input.InteractionID, input.RequestDigest); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := state.ClaimInteraction(ctx, input); err != nil || !claimed {
		t.Fatalf("retry claim = %v, %v", claimed, err)
	}
	if err := state.CompleteInteraction(ctx, input.InteractionID, input.RequestDigest,
		InteractionFailed, "", "Teamup rejected the message", "validation_failed"); err != nil {
		t.Fatal(err)
	}
	record, err := state.GetInteraction(ctx, input.InteractionID)
	if err != nil || record.State != InteractionFailed || record.TeamupMessageID != "" || record.Failure != "validation_failed" {
		t.Fatalf("failed record = %#v, %v", record, err)
	}
}

func TestOutboundJournalTransitionsAndOrdering(t *testing.T) {
	ctx := context.Background()
	state, _ := openJournalStore(t)
	inputs := []OutboundInput{
		{TeamupMessageID: testMessageB, AcceptedSequence: 8, Payload: "second", Nonce: testNonceB},
		{TeamupMessageID: testMessageA, AcceptedSequence: 7, Payload: "first", Nonce: testNonceA},
	}
	for _, input := range inputs {
		record, created, err := state.EnsureOutbound(ctx, input)
		if err != nil || !created || record.State != OutboundPending {
			t.Fatalf("ensure = %#v, %v, %v", record, created, err)
		}
	}
	pending, err := state.ListPendingOutbounds(ctx, 10)
	if err != nil || len(pending) != 2 || pending[0].TeamupMessageID != testMessageA || pending[1].TeamupMessageID != testMessageB {
		t.Fatalf("pending = %#v, %v", pending, err)
	}
	record, claimed, err := state.ClaimOutbound(ctx, testMessageA)
	if err != nil || !claimed || record.State != OutboundExecuting {
		t.Fatalf("claim = %#v, %v, %v", record, claimed, err)
	}
	if _, claimed, err := state.ClaimOutbound(ctx, testMessageA); err != nil || claimed {
		t.Fatalf("duplicate claim = %v, %v", claimed, err)
	}
	if err := state.CompleteOutbound(ctx, testMessageA, OutboundSucceeded, "987654", ""); err != nil {
		t.Fatal(err)
	}
	if err := state.CompleteOutbound(ctx, testMessageA, OutboundFailed, "", "again"); err == nil {
		t.Fatal("terminal outbound was completed twice")
	}
	replayed, created, err := state.EnsureOutbound(ctx, inputs[1])
	if err != nil || created || replayed.State != OutboundSucceeded || replayed.DiscordMessageID != "987654" {
		t.Fatalf("replay = %#v, %v, %v", replayed, created, err)
	}
	changed := inputs[1]
	changed.Payload = "changed"
	if _, _, err := state.EnsureOutbound(ctx, changed); err == nil {
		t.Fatal("changed outbound replay was accepted")
	}
}

func TestOpenConservativelyRecoversInterruptedEffects(t *testing.T) {
	ctx := context.Background()
	state, directory := openJournalStore(t)
	input := interactionInput("125", `{"request":"retryable"}`)
	if _, claimed, err := state.ClaimInteraction(ctx, input); err != nil || !claimed {
		t.Fatalf("interaction claim = %v, %v", claimed, err)
	}
	outbound := OutboundInput{TeamupMessageID: testMessageA, AcceptedSequence: 3, Payload: "may have sent", Nonce: testNonceA}
	if _, _, err := state.EnsureOutbound(ctx, outbound); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := state.ClaimOutbound(ctx, outbound.TeamupMessageID); err != nil || !claimed {
		t.Fatalf("outbound claim = %v, %v", claimed, err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, directory, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	interaction, err := reopened.GetInteraction(ctx, input.InteractionID)
	if err != nil || interaction.State != InteractionPending {
		t.Fatalf("interaction recovery = %#v, %v", interaction, err)
	}
	if pending, err := reopened.ListPendingInteractions(ctx, 10); err != nil || len(pending) != 1 || pending[0].InteractionID != input.InteractionID {
		t.Fatalf("pending interactions after recovery = %#v, %v", pending, err)
	}
	record, err := reopened.GetOutbound(ctx, outbound.TeamupMessageID)
	if err != nil || record.State != OutboundOutcomeUnknown || record.Failure == "" {
		t.Fatalf("outbound recovery = %#v, %v", record, err)
	}
	if pending, err := reopened.ListPendingOutbounds(ctx, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after recovery = %#v, %v", pending, err)
	}
}

func TestMigrationFromVersionOnePreservesIdentityAndSync(t *testing.T) {
	ctx := context.Background()
	state, directory := openJournalStore(t)
	if err := state.SaveSyncState(ctx, 9, 6); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(directory, "discord-bridge.sqlite3")
	db, err := sql.Open("sqlite", "file:"+database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE outbound_journal; DROP TABLE interaction_journal; PRAGMA user_version=1`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, directory, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	syncState, err := reopened.LoadSyncState(ctx)
	if err != nil || syncState.DurableCursor != 9 || syncState.MessageWatermark != 6 {
		t.Fatalf("sync state = %#v, %v", syncState, err)
	}
	var version int
	if err := reopened.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("version = %d, %v", version, err)
	}
}

func TestJournalSchemaAndInputBoundsExcludeSecrets(t *testing.T) {
	ctx := context.Background()
	state, _ := openJournalStore(t)
	for _, table := range []string{"interaction_journal", "outbound_journal"} {
		rows, err := state.db.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(name, "token") || strings.Contains(name, "secret") {
				t.Fatalf("secret-bearing column %q in %s", name, table)
			}
		}
		rows.Close()
	}
	badDigest := interactionInput("126", `{"valid":true}`)
	badDigest.RequestDigest = strings.Repeat("0", 64)
	if _, _, err := state.ClaimInteraction(ctx, badDigest); err == nil {
		t.Fatal("mismatched digest was accepted")
	}
	if _, _, err := state.EnsureOutbound(ctx, OutboundInput{
		TeamupMessageID: testMessageA, AcceptedSequence: 1,
		Payload: strings.Repeat("x", maximumOutboundPayloadBytes+1), Nonce: testNonceA,
	}); err == nil {
		t.Fatal("oversized payload was accepted")
	}
	if _, err := state.GetInteraction(ctx, "999"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing interaction error = %v", err)
	}
}
