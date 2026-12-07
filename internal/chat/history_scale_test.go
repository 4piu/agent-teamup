package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

const historySeedMessageCount = 1025

func TestLongHistoryPaginationRestartAndIntegrity(t *testing.T) {
	config := Config{}
	room := newRoomFixtureWithConfig(t, config)
	firstChannel, err := room.repo.CreateChannel(room.ctx, room.actor, "history-a-key", "history-a", "")
	if err != nil {
		t.Fatal(err)
	}
	secondChannel, err := room.repo.CreateChannel(room.ctx, room.actor, "history-b-key", "history-b", "")
	if err != nil {
		t.Fatal(err)
	}
	firstAgent, _, err := room.repo.FindOrCreateAgent(room.ctx,
		AgentSubject{Namespace: "fixture/r8", Value: "history-first"}, "History first", "")
	if err != nil {
		t.Fatal(err)
	}
	secondAgent, _, err := room.repo.FindOrCreateAgent(room.ctx,
		AgentSubject{Namespace: "fixture/r8", Value: "history-second"}, "History second", "")
	if err != nil {
		t.Fatal(err)
	}
	channels := []string{room.boot.Global.ID, firstChannel.ID, secondChannel.ID}
	priorities := []string{"normal", "urgent"}
	expected := make([]Message, 0, historySeedMessageCount)
	requests := make([]SendMessageRequest, 0, historySeedMessageCount)

	for index := 0; index < historySeedMessageCount; index++ {
		recipients := []string{room.boot.Human.ID}
		switch index % 3 {
		case 1:
			recipients = []string{firstAgent.ID}
		case 2:
			recipients = []string{room.boot.Human.ID, secondAgent.ID}
		}
		request := SendMessageRequest{
			IdempotencyKey: fmt.Sprintf("history-seed-%04d", index), ChannelID: channels[index%len(channels)],
			RecipientIDs: recipients, ContentFormat: "text/plain",
			ContentText: fmt.Sprintf("%04d:%s", index, strings.Repeat(string(rune('a'+index%26)), 1019)),
			Priority:    priorities[index%len(priorities)],
		}
		requests = append(requests, request)
		if index == 600 {
			oldHandle := room.operator.Handle
			restartFixtureRoom(t, room, config, "instance-history-restart")
			if _, err := room.repo.LookupSession(room.ctx, oldHandle); !errors.Is(err, session.ErrUnauthenticated) {
				t.Fatalf("pre-restart handle: %v", err)
			}
		}
		result, sendErr := room.repo.SendMessage(room.ctx, room.actor, request)
		if sendErr != nil {
			t.Fatalf("send %d: %v", index, sendErr)
		}
		expected = append(expected, result.Message)
	}

	replayed, err := room.repo.SendMessage(room.ctx, room.actor, requests[0])
	if err != nil || !replayed.Replayed || replayed.Message.ID != expected[0].ID {
		t.Fatalf("restart idempotency replay = %#v, %v", replayed, err)
	}

	forward := collectHistoryPages(t, room.repo, MessageFilter{Limit: 100})
	assertHistoryMessageSet(t, forward, expected, true)
	anchor := expected[len(expected)-1].AcceptedSequence
	backward := collectHistoryPages(t, room.repo, MessageFilter{AtOrBeforeSequence: &anchor, Limit: 100})
	assertHistoryMessageSet(t, backward, expected, false)

	channelMessages := collectHistoryPages(t, room.repo, MessageFilter{ChannelID: firstChannel.ID, Limit: 100})
	assertHistoryFilterCount(t, channelMessages, func(message Message) bool { return message.ChannelID == firstChannel.ID }, expected)
	humanMessages := collectHistoryPages(t, room.repo, MessageFilter{RecipientMemberID: room.boot.Human.ID, Limit: 100})
	assertHistoryFilterCount(t, humanMessages, func(message Message) bool {
		return containsString(message.RecipientIDs, room.boot.Human.ID)
	}, expected)
	priorityMessages := collectHistoryPages(t, room.repo, MessageFilter{Priority: "urgent", Limit: 100})
	assertHistoryFilterCount(t, priorityMessages, func(message Message) bool { return message.Priority == "urgent" }, expected)
	firstInbox := collectInboxPages(t, room.repo, firstAgent.ID)
	assertHistoryFilterCount(t, firstInbox, func(message Message) bool {
		return containsString(message.RecipientIDs, firstAgent.ID)
	}, expected)

	eventCursor, acceptedEvents := int64(0), 0
	for {
		page, listErr := room.repo.ListPublicEvents(room.ctx, EventViewer{}, eventCursor, 100)
		if listErr != nil {
			t.Fatal(listErr)
		}
		if page.ThroughSequence < eventCursor || page.HasMore && page.ThroughSequence == eventCursor {
			t.Fatalf("event cursor did not advance: before=%d page=%#v", eventCursor, page)
		}
		for _, event := range page.Events {
			if event.EventType == "message.accepted" {
				acceptedEvents++
			}
		}
		eventCursor = page.ThroughSequence
		if !page.HasMore {
			break
		}
	}
	if acceptedEvents != historySeedMessageCount {
		t.Fatalf("message.accepted events = %d, want %d", acceptedEvents, historySeedMessageCount)
	}
	var watermark int64
	if err := room.store.DB().QueryRow("SELECT coalesce(max(sequence), 0) FROM durable_events").Scan(&watermark); err != nil || eventCursor != watermark {
		t.Fatalf("event cursor=%d watermark=%d err=%v", eventCursor, watermark, err)
	}

	var readers sync.WaitGroup
	errorsFound := make(chan error, 32)
	for index := 0; index < 32; index++ {
		readers.Add(1)
		go func(after int64) {
			defer readers.Done()
			_, readErr := room.repo.ListMessages(context.Background(), MessageFilter{AfterSequence: after, Limit: 100})
			errorsFound <- readErr
		}(int64(index))
	}
	readers.Wait()
	close(errorsFound)
	for readErr := range errorsFound {
		if readErr != nil {
			t.Errorf("concurrent history read: %v", readErr)
		}
	}
	stats := room.store.DB().Stats()
	if stats.MaxOpenConnections != 8 || stats.OpenConnections > stats.MaxOpenConnections {
		t.Fatalf("SQLite pool stats = %#v", stats)
	}

	assertCount(t, room.store.DB(), "SELECT count(*) FROM messages", historySeedMessageCount)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM idempotency_records", historySeedMessageCount+2)
	// Retained messages each have one idempotency row, alongside the two
	// channel-create rows; message creation adds no activity-ledger copy.
	assertCount(t, room.store.DB(), "SELECT count(*) FROM activity_records", 2)
	if got := len(room.sessions.Snapshots()); got != 1 {
		t.Fatalf("session count %d", got)
	}
	assertHistorySQLiteIntegrity(t, room.store)
	if _, err := room.store.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(room.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() >= 32<<20 {
		t.Fatalf("history fixture database grew to %d bytes", info.Size())
	}
}

func TestRoomEntitiesOutgrowFormerLifetimeCaps(t *testing.T) {
	room := newRoomFixture(t)
	const agentWaveSize = 129 // More than the former 128-member cohort ceiling.
	firstWave := make([]Member, 0, agentWaveSize)
	for index := 0; index < agentWaveSize; index++ {
		member, created, err := room.repo.FindOrCreateAgent(room.ctx,
			AgentSubject{Namespace: "fixture/member-capacity", Value: fmt.Sprintf("first-%03d", index)},
			fmt.Sprintf("First %03d", index), "")
		if err != nil || !created {
			t.Fatalf("create first-wave agent %d: created=%t err=%v", index, created, err)
		}
		firstWave = append(firstWave, member)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channel_cohort_members WHERE channel_id = ?", agentWaveSize, room.boot.Global.ID)
	for _, member := range firstWave {
		if _, err := dismissMember(room, room.actor, member.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Dismissal is final: the subject is refused, never revived.
	if _, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/member-capacity", Value: "first-000"}, "First 000", ""); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("dismissed subject = %v", err)
	}
	retained, err := room.repo.GetMember(room.ctx, firstWave[0].ID)
	if err != nil || retained.Membership != MemberDismissed {
		t.Fatalf("retained dismissed identity = %#v, %v", retained, err)
	}
	secondWave := make([]Member, 0, agentWaveSize)
	for index := 0; index < agentWaveSize; index++ {
		member, created, err := room.repo.FindOrCreateAgent(room.ctx,
			AgentSubject{Namespace: "fixture/member-capacity", Value: fmt.Sprintf("second-%03d", index)},
			fmt.Sprintf("Second %03d", index), "")
		if err != nil || !created {
			t.Fatalf("create retained member %d: created=%t err=%v", index, created, err)
		}
		secondWave = append(secondWave, member)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM members WHERE kind<>'system'", 1+2*agentWaveSize)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channel_cohort_members WHERE channel_id = ?", agentWaveSize, room.boot.Global.ID)

	var cohortChannel Channel
	var archivedChannel Channel
	for index := 0; index < 129; index++ { // More than the former 128-channel ceiling including global.
		result, err := room.repo.CreateChannel(room.ctx, room.actor, fmt.Sprintf("stress-key-%03d", index), fmt.Sprintf("stress-%03d", index), "")
		if err != nil {
			t.Fatalf("create channel %d: %v", index, err)
		}
		if index == 0 {
			cohortChannel = result.Channel
		}
		if index == 1 {
			archivedChannel = result.Channel
		}
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM channels", 130)
	cohortMemberIDs := make([]string, 0, len(secondWave))
	for _, member := range secondWave {
		cohortMemberIDs = append(cohortMemberIDs, member.ID)
	}
	if _, err := room.repo.SetChannelCohort(room.ctx, room.actor, cohortChannel.ID, cohortChannel.Revision,
		cohortMemberIDs); err != nil {
		t.Fatalf("replace cohort with %d members: %v", len(secondWave), err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channel_cohort_members WHERE channel_id = ?", agentWaveSize, cohortChannel.ID)
	if _, err := room.repo.ArchiveChannel(room.ctx, room.actor, archivedChannel.ID, archivedChannel.Revision); err != nil {
		t.Fatal(err)
	}
	archived, err := room.repo.GetChannel(room.ctx, EventViewer{}, archivedChannel.ID)
	if err != nil || archived.Status != "archived" {
		t.Fatalf("retained archived channel = %#v, %v", archived, err)
	}

	maximumInstruction := strings.Repeat("x", maxInstructionBytes)
	channels, err := room.repo.ListChannels(room.ctx, EventViewer{})
	if err != nil {
		t.Fatal(err)
	}
	for _, channel := range channels {
		if channel.Status == "archived" {
			continue
		}
		text := "Current instruction"
		if channel.Global {
			text = maximumInstruction
		}
		if _, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, 0, text); err != nil {
			t.Fatalf("set maximum instruction for %s: %v", channel.ID, err)
		}
	}
	assertHistoryRejectionLeavesStateIntact(t, room, ErrInvalidRequest, func() error {
		_, err := room.repo.UpdateInstruction(room.ctx, room.actor, room.boot.Global.ID, 1, maximumInstruction+"x")
		return err
	})
	assertCount(t, room.store.DB(), "SELECT count(*) FROM channel_instructions", 129)
	started := time.Now()
	snapshot, err := room.repo.ReadDurableSnapshot(room.ctx, EventViewer{})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("room fixture snapshot: %d bytes, %s read and encode", len(encoded), time.Since(started))
	// The human plus the second wave; dismissed first-wave members are never revived.
	if len(snapshot.Members) != 1+agentWaveSize || len(snapshot.Channels) != 130 {
		t.Fatalf("snapshot lost active roster entities: %d members, %d channels", len(snapshot.Members), len(snapshot.Channels))
	}
	// Dismissal, channel administration, and instruction administration each
	// retain compact activity rows; this records current no-pruning growth.
	assertCount(t, room.store.DB(), "SELECT count(*) FROM activity_records",
		agentWaveSize+129+1+1+129)
	assertHistorySQLiteIntegrity(t, room.store)
}

func restartFixtureRoom(t *testing.T, room *roomFixture, config Config, instanceID string) {
	t.Helper()
	if err := room.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenWithOptions(testProjectID, room.path, storage.Options{Now: room.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := session.NewManager(instanceID, session.Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	config.Clock = room.clock
	if config.Instructions == nil {
		config.Instructions = room.files
	}
	repository, err := New(room.ctx, store, manager, config)
	if err != nil {
		t.Fatal(err)
	}
	operator, err := repository.IssueOperatorSession(room.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	room.store, room.sessions, room.repo = store, manager, repository
	room.operator, room.actor = operator, ActorFromSession(operator.Session)
}

func collectHistoryPages(t *testing.T, repository *Repository, filter MessageFilter) []Message {
	t.Helper()
	result := make([]Message, 0)
	for {
		page, err := repository.ListMessages(context.Background(), filter)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, page.Messages...)
		if !page.HasMore {
			return result
		}
		if filter.AtOrBeforeSequence != nil {
			if page.NextAtOrBeforeSequence == nil {
				t.Fatal("backward page omitted continuation cursor")
			}
			filter.AtOrBeforeSequence = page.NextAtOrBeforeSequence
		} else {
			filter.AfterSequence, filter.AfterSequenceSet = page.NextAfterSequence, true
		}
	}
}

func collectInboxPages(t *testing.T, repository *Repository, memberID string) []Message {
	t.Helper()
	filter := MessageFilter{Limit: 100, RecipientMemberID: memberID}
	result := make([]Message, 0)
	for {
		page, err := repository.ListMessages(context.Background(), filter)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, page.Messages...)
		if !page.HasMore {
			return result
		}
		filter.AfterSequence, filter.AfterSequenceSet = page.NextAfterSequence, true
	}
}

func assertHistoryMessageSet(t *testing.T, got, want []Message, requireOrder bool) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("message count = %d, want %d", len(got), len(want))
	}
	gotIDs, wantIDs := make([]string, len(got)), make([]string, len(want))
	seen := make(map[string]bool, len(got))
	for index, message := range got {
		if seen[message.ID] {
			t.Fatalf("duplicate message %s", message.ID)
		}
		seen[message.ID], gotIDs[index] = true, message.ID
	}
	for index, message := range want {
		wantIDs[index] = message.ID
	}
	if !requireOrder {
		sort.Strings(gotIDs)
		sort.Strings(wantIDs)
	}
	if strings.Join(gotIDs, "\n") != strings.Join(wantIDs, "\n") {
		t.Fatal("history IDs have a gap or unexpected member")
	}
}

func assertHistoryFilterCount(t *testing.T, got []Message, predicate func(Message) bool, all []Message) {
	t.Helper()
	want := 0
	for _, message := range all {
		if predicate(message) {
			want++
		}
	}
	if len(got) != want {
		t.Fatalf("filtered message count = %d, want %d", len(got), want)
	}
	for _, message := range got {
		if !predicate(message) {
			t.Fatalf("filtered result included %s", message.ID)
		}
	}
}

func assertHistoryRejectionLeavesStateIntact(t *testing.T, room *roomFixture, want error, operation func() error) {
	t.Helper()
	beforeMembers := queryCount(t, room.store.DB(), "SELECT count(*) FROM members")
	beforeChannels := queryCount(t, room.store.DB(), "SELECT count(*) FROM channels")
	beforeInstructions := queryCount(t, room.store.DB(), "SELECT count(*) FROM channel_instructions")
	beforeWatermark := queryCount(t, room.store.DB(), "SELECT coalesce(max(sequence), 0) FROM durable_events")
	if err := operation(); !errors.Is(err, want) {
		t.Fatalf("over-limit operation = %v, want %v", err, want)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM members"); got != beforeMembers {
		t.Fatalf("rejection changed members: %d -> %d", beforeMembers, got)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM channels"); got != beforeChannels {
		t.Fatalf("rejection changed channels: %d -> %d", beforeChannels, got)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM channel_instructions"); got != beforeInstructions {
		t.Fatalf("rejection changed instructions: %d -> %d", beforeInstructions, got)
	}
	if got := queryCount(t, room.store.DB(), "SELECT coalesce(max(sequence), 0) FROM durable_events"); got != beforeWatermark {
		t.Fatalf("rejection changed watermark: %d -> %d", beforeWatermark, got)
	}
}

func assertHistorySQLiteIntegrity(t *testing.T, store *storage.Store) {
	t.Helper()
	var integrity string
	if err := store.DB().QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check = %q, %v", integrity, err)
	}
	rows, err := store.DB().Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign_key_check reported a violation")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
