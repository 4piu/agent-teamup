package chat

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
)

// longLeaseRoom is a room whose sessions outlive the days its tests skip.
func longLeaseRoom(t *testing.T) *roomFixture {
	t.Helper()
	return newRoomFixtureWithSessions(t, Config{}, session.Config{LeaseDuration: 60 * 24 * time.Hour})
}

func countEvents(t *testing.T, room *roomFixture, eventType string) int {
	t.Helper()
	return queryCount(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='`+eventType+`'`)
}

// addEvents appends n room events and returns the watermark.
func addEvents(t *testing.T, room *roomFixture, n int) int64 {
	t.Helper()
	for i := 0; i < n; i++ {
		err := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
			return room.repo.appendEvent(room.ctx, tx, Actor{}, "config.changed", "room", room.repo.store.ProjectID(), nil)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, watermark, err := room.repo.PublicEventBounds(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return watermark
}

func TestWorkerReportAppendsStateEventOnlyOnChange(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "scaleroom-worker")
	host, actor := installWorkerHost(t, room)
	put := func(change func(*WorkerReport)) {
		t.Helper()
		report := validWorkerReport()
		change(&report)
		if err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, report); err != nil {
			t.Fatal(err)
		}
	}
	steps := []struct {
		name   string
		change func(*WorkerReport)
		want   int
	}{
		{"first report", func(*WorkerReport) {}, 1},
		{"same report", func(*WorkerReport) {}, 1},
		{"new context and quota as_of only", func(r *WorkerReport) {
			r.Context = &WorkerContext{UsedTokens: 9999}
			r.Limits = []RuntimeLimitWindow{{BucketID: "account", Slot: "five_hour", Kind: "five_hour", WindowMinutes: 300, UsedPercent: 50, Source: "claude.stream", ObservedAt: testEpoch.Add(time.Hour)}}
		}, 1},
		{"sub-state", func(r *WorkerReport) { s := "busy"; r.SubState = &s }, 2},
		{"state", func(r *WorkerReport) { r.SubState, r.State = nil, "stopped" }, 3},
		{"model", func(r *WorkerReport) {
			m := "model-b"
			r.SubState, r.State, r.Model = nil, "stopped", &m
		}, 4},
		{"quota figure", func(r *WorkerReport) {
			m := "model-b"
			r.SubState, r.State, r.Model = nil, "stopped", &m
			r.Limits = []RuntimeLimitWindow{{BucketID: "account", Slot: "five_hour", Kind: "five_hour", WindowMinutes: 300, UsedPercent: 60, Source: "claude.stream", ObservedAt: testEpoch}}
		}, 5},
	}
	for _, step := range steps {
		put(step.change)
		if got := countEvents(t, room, "worker.state"); got != step.want {
			t.Fatalf("%s: worker.state events = %d, want %d", step.name, got, step.want)
		}
	}
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Worker == nil || member.Worker.Context == nil || member.Worker.Context.UsedTokens != 12 {
		t.Fatalf("last report context = %#v, %v", member.Worker, err)
	}
	put(func(r *WorkerReport) { r.Context = &WorkerContext{UsedTokens: 77} })
	if member, err = room.repo.GetMember(room.ctx, agent.Member.ID); err != nil || member.Worker.Context.UsedTokens != 77 {
		t.Fatalf("context-only report was not stored: %#v, %v", member.Worker, err)
	}
}

func TestHostReportAppendsEventOnlyWhenTheReportChanged(t *testing.T) {
	room := newRoomFixture(t)
	host, actor := installWorkerHost(t, room)
	candidates := []WorkerCandidate{{Conversation: "a", Title: "A", Folder: "/a"}, {Conversation: "b", Title: "B", Folder: "/b"}}
	put := func(folder string, candidates []WorkerCandidate) {
		t.Helper()
		report := CapabilityReport{DefaultFolder: folder, Adapters: []AdapterCapabilities{{Adapter: "test-adapter", Candidates: candidates}}}
		if err := room.repo.PutHostReport(room.ctx, actor, host, report); err != nil {
			t.Fatal(err)
		}
	}
	put("/f", candidates)
	put("/f", []WorkerCandidate{candidates[1], candidates[0]})
	if got := countEvents(t, room, "host.updated"); got != 1 {
		t.Fatalf("reordered candidates produced %d host.updated, want 1", got)
	}
	put("/f", append(candidates, WorkerCandidate{Conversation: "c", Title: "C", Folder: "/c"}))
	if got := countEvents(t, room, "host.updated"); got != 2 {
		t.Fatalf("a new candidate produced %d host.updated, want 2", got)
	}
}

func TestEveryDurableEventIsStoredWithAnEmptyPayload(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "scaleroom-payload")
	mustSend(t, room, basicMessageRequest(room, "payload", []string{agent.Member.ID}))
	if err := room.repo.AppendConfigChanged(room.ctx, "rev", []string{"settings"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if queryCount(t, room.store.DB(), `SELECT count(*) FROM durable_events`) < 3 {
		t.Fatal("fixture wrote too few events")
	}
	assertCount(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE payload_json<>'{}'`, 0)
}

func TestPruneRemovesOldEventsKeepsRecordsAndRaisesFloor(t *testing.T) {
	room := longLeaseRoom(t)
	agent := mustAttachAgent(t, room, "scaleroom-prune")
	old := mustSend(t, room, basicMessageRequest(room, "old", []string{agent.Member.ID}))
	room.clock.Advance(8 * 24 * time.Hour)
	fresh := mustSend(t, room, basicMessageRequest(room, "fresh", []string{agent.Member.ID}))
	if err := room.repo.Prune(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE sequence<=?`, 0, old.Message.AcceptedSequence)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE sequence=?`, 1, fresh.Message.AcceptedSequence)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM messages`, 2)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM message_receipts`, 2)
	floor, watermark, err := room.repo.PublicEventBounds(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var newestPruned int64
	if err := room.store.DB().QueryRow(`SELECT min(sequence)-1 FROM durable_events`).Scan(&newestPruned); err != nil {
		t.Fatal(err)
	}
	if floor < old.Message.AcceptedSequence || floor > newestPruned || floor >= watermark {
		t.Fatalf("floor = %d, oldest kept = %d, watermark = %d", floor, newestPruned+1, watermark)
	}
	if _, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, floor-1, 10); err == nil {
		t.Fatal("a cursor below the floor was served")
	}
	if page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, floor, 100); err != nil || len(page.Events) == 0 {
		t.Fatalf("cursor at the floor = %+v, %v", page, err)
	}
}

func TestPruneKeepsWhatAnOpenStreamHasNotPassed(t *testing.T) {
	room := longLeaseRoom(t)
	first := addEvents(t, room, 20)
	registration, _, _, _, reset, err := room.repo.RegisterLiveCursor(room.ctx, room.operator.Handle, first-10, true)
	if err != nil || reset {
		t.Fatalf("register = reset %v, %v", reset, err)
	}
	defer room.repo.UnregisterLive(registration)
	room.clock.Advance(8 * 24 * time.Hour)
	addEvents(t, room, 1)
	if err := room.repo.Prune(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE sequence>?`, 11, first-10)
	floor, _, _ := room.repo.PublicEventBounds(room.ctx)
	if floor != first-10 {
		t.Fatalf("floor = %d, want the stream's position %d", floor, first-10)
	}
	room.repo.SetStreamPosition(registration, first)
	if err := room.repo.Prune(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), `SELECT count(*) FROM durable_events`, 1)
}

func TestPruneKeepsTheNewestRuntimeEventOfEachService(t *testing.T) {
	room := longLeaseRoom(t)
	services := []string{mustGenerateID(t, "svc"), mustGenerateID(t, "svc")}
	for round := 0; round < 3; round++ {
		for _, service := range services {
			err := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
				return room.repo.appendEvent(room.ctx, tx, Actor{}, "service.runtime.updated", "service", service, nil)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	room.clock.Advance(8 * 24 * time.Hour)
	addEvents(t, room, 1)
	if err := room.repo.Prune(room.ctx); err != nil {
		t.Fatal(err)
	}
	for _, service := range services {
		assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='service.runtime.updated' AND affected_entity_id=?`, 1, service)
	}
	assertCount(t, room.store.DB(), `SELECT count(*) FROM durable_events WHERE event_type='config.changed'`, 1)
}

func TestPruneWorksInBoundedTransactions(t *testing.T) {
	room := longLeaseRoom(t)
	initial := queryCount(t, room.store.DB(), `SELECT count(*) FROM durable_events`)
	addEvents(t, room, 2500)
	room.clock.Advance(8 * 24 * time.Hour)
	for want, left := range []int{initial + 1500, initial + 500, 0} {
		more, err := room.repo.pruneEventsBatch(room.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := queryCount(t, room.store.DB(), `SELECT count(*) FROM durable_events`); got != left {
			t.Fatalf("batch %d left %d events, want %d", want, got, left)
		}
		if more != (left > 0) {
			t.Fatalf("batch %d more = %v", want, more)
		}
	}
}

func TestPruneExpiresRequestLedgersAfterTheConfiguredTime(t *testing.T) {
	room := longLeaseRoom(t)
	agent := mustAttachAgent(t, room, "scaleroom-ledger")
	request := basicMessageRequest(room, "ledger-key", []string{agent.Member.ID})
	first := mustSend(t, room, request)
	room.clock.Advance(time.Hour)
	if again := mustSend(t, room, request); !again.Replayed || again.Message.ID != first.Message.ID {
		t.Fatalf("a retry within the window = %+v", again)
	}
	room.clock.Advance(24 * time.Hour)
	if err := room.repo.Prune(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), `SELECT count(*) FROM idempotency_records`, 0)
	if later := mustSend(t, room, request); later.Replayed || later.Message.ID == first.Message.ID {
		t.Fatalf("a retry after the window = %+v", later)
	}
}

func TestPruneExpiresEveryLedgerNotOnlyMessageCreates(t *testing.T) {
	room := longLeaseRoom(t)
	agent := mustAttachAgent(t, room, "scaleroom-ledgers")
	host, _ := installWorkerHost(t, room)
	sent := mustSend(t, room, basicMessageRequest(room, "ledgers", []string{agent.Member.ID}))
	project := room.repo.store.ProjectID()
	old := room.clock.Now().UnixMicro()
	fresh := room.clock.Now().Add(48 * time.Hour).UnixMicro()
	digest := make([]byte, 32)
	for _, age := range []int64{old, fresh} {
		key := fmt.Sprintf("key-%d", age)
		for _, statement := range []string{
			`INSERT INTO consumed_channel_create_keys(project_id,actor_scope,idempotency_key,request_digest_sha256,deleted_at_us) VALUES(?,'operator',?,?,?)`,
			`INSERT INTO bridge_message_idempotency(project_id,service_id,idempotency_key,request_digest_sha256,result_message_id,created_at_us) VALUES(?,'` + host.HostID + `',?,?,'` + sent.Message.ID + `',?)`,
			`INSERT INTO reaction_requests(project_id,actor_scope,operation,idempotency_key,request_digest_sha256,message_id,emoji,changed,reactions_sequence,created_at_us) VALUES(?,'operator','reaction.add',?,?,'` + sent.Message.ID + `','ok',1,0,?)`,
			`INSERT INTO question_batch_requests(project_id,actor_scope,operation,idempotency_key,request_digest_sha256,message_id,result_json,created_at_us) VALUES(?,'operator','question_batch.submit',?,?,'` + sent.Message.ID + `','{}',?)`,
		} {
			if _, err := room.store.DB().Exec(statement, project, key, digest, age); err != nil {
				t.Fatalf("%v\n%s", err, statement)
			}
		}
	}
	room.clock.Advance(25 * time.Hour)
	if err := room.repo.Prune(room.ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"consumed_channel_create_keys", "bridge_message_idempotency", "reaction_requests", "question_batch_requests"} {
		assertCount(t, room.store.DB(), `SELECT count(*) FROM `+table, 1)
		assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM `+table+` WHERE idempotency_key=?`, 1, fmt.Sprintf("key-%d", fresh))
	}
}

func TestAStreamFarBehindResetsAndOneWithinTheBoundReplays(t *testing.T) {
	room := newRoomFixture(t)
	room.repo.SettingsHolder().UpdateForTest(func(s *settings.Settings) { s.MaxReplayEvents = 100 })
	watermark := addEvents(t, room, 150)
	for _, test := range []struct {
		after int64
		reset bool
	}{{watermark - 100, false}, {watermark - 101, true}, {0, true}} {
		registration, _, _, cursor, reset, err := room.repo.RegisterLiveCursor(room.ctx, room.operator.Handle, test.after, true)
		if err != nil {
			t.Fatal(err)
		}
		room.repo.UnregisterLive(registration)
		if reset != test.reset || reset && cursor != watermark {
			t.Fatalf("after %d: reset %v cursor %d, want reset %v at %d", test.after, reset, cursor, test.reset, watermark)
		}
	}
}

func TestInstructionChangesReadThroughTheWatermarkBelowTheFloor(t *testing.T) {
	room := longLeaseRoom(t)
	agent := mustAttachAgent(t, room, "scaleroom-instructions")
	_, watermark, _ := room.repo.PublicEventBounds(room.ctx)
	quiet, err := room.repo.InstructionChangesAfter(room.ctx, agent.Member.ID, 0)
	if err != nil || quiet.ThroughSequence != watermark {
		t.Fatalf("quiet answer = %+v (watermark %d), %v", quiet, watermark, err)
	}
	if len(quiet.Changed) == 0 || quiet.Changed[0].Source != "room" {
		t.Fatalf("answer from the start = %+v", quiet)
	}
	next := addEvents(t, room, 1)
	again, err := room.repo.InstructionChangesAfter(room.ctx, agent.Member.ID, quiet.ThroughSequence)
	if err != nil || len(again.Changed) != 0 || again.ThroughSequence != next {
		t.Fatalf("no change = %+v (watermark %d), %v", again, next, err)
	}
	// Give the member two readable channels that change after its cursor.
	var want []InstructionChange
	for _, name := range []string{"z-first-edit", "a-second-edit"} {
		channel, err := room.repo.CreateChannel(room.ctx, room.actor, name, name, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.SetChannelCohort(room.ctx, room.actor, channel.ID, channel.Revision, []string{agent.Member.ID}); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, 0, "initial"); err != nil {
			t.Fatal(err)
		}
		updated, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, 1, "current")
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, InstructionChange{Source: "channel", ChannelID: channel.ID, Name: name, Revision: updated.Revision})
	}
	_, allEdits, err := room.repo.PublicEventBounds(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	addEvents(t, room, 1)
	room.clock.Advance(8 * 24 * time.Hour)
	latest := addEvents(t, room, 1)
	if err := room.repo.Prune(room.ctx); err != nil {
		t.Fatal(err)
	}
	floor, _, err := room.repo.PublicEventBounds(room.ctx)
	if err != nil || floor <= next || floor <= allEdits || floor >= latest {
		t.Fatalf("fixture floor = %d, cursor = %d, last edit watermark = %d, latest = %d, err = %v", floor, next, allEdits, latest, err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type IN ('room.instructions.updated', 'channel.instructions.updated')", 0)

	got, err := room.repo.InstructionChangesAfter(room.ctx, agent.Member.ID, next)
	if err != nil || got.ThroughSequence != latest || !slices.Equal(got.Changed, want) {
		t.Errorf("below-floor answer = %+v, %v, want %+v through %d", got, err, want, latest)
	}
	unchanged, err := room.repo.InstructionChangesAfter(room.ctx, agent.Member.ID, allEdits)
	if err != nil || unchanged.ThroughSequence != latest || unchanged.Changed == nil || len(unchanged.Changed) != 0 {
		t.Errorf("no changes after last edit = %+v, %v", unchanged, err)
	}
}

func TestOpenDeadlineIsClearedWhenTheReceiptLeavesOpen(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	sender := mustAttachAgent(t, room, "scaleroom-asker")
	replier := mustAttachAgent(t, room, "scaleroom-replier")
	silent, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "scaleroom-silent"}, "Silent worker", "")
	if err != nil {
		t.Fatal(err)
	}
	within := int64(1000)
	request := basicMessageRequest(room, "open-deadline", []string{replier.Member.ID, silent.ID, room.boot.Human.ID})
	request.ReplyFromMemberIDs = request.RecipientIDs
	request.ReplyWithinMS = &within
	sent, err := room.repo.SendMessage(room.ctx, ActorFromSession(sender.Issued.Session), request)
	if err != nil {
		t.Fatal(err)
	}
	open := func() int {
		return queryCount(t, room.store.DB(), `SELECT count(*) FROM message_receipts WHERE open_reply_by_us IS NOT NULL`)
	}
	if got := open(); got != 2 {
		t.Fatalf("open deadlines after send = %d, want the two agents", got)
	}
	reply := basicMessageRequest(room, "open-deadline-reply", []string{sender.Member.ID})
	reply.ReplyToMessageID = sent.Message.ID
	if _, err := room.repo.SendMessage(room.ctx, ActorFromSession(replier.Issued.Session), reply); err != nil {
		t.Fatal(err)
	}
	if got := open(); got != 1 {
		t.Fatalf("open deadlines after a reply = %d, want 1", got)
	}
	room.clock.Advance(time.Second)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	if got := open(); got != 0 {
		t.Fatalf("open deadlines after the pass = %d, want 0", got)
	}
}

func TestHistoryAndAttachmentQueriesWalkAnIndex(t *testing.T) {
	room := newRoomFixture(t)
	member := mustGenerateID(t, "mem")
	for name, test := range map[string]struct {
		filter MessageFilter
		text   string
		index  string
	}{
		"recipient": {MessageFilter{RecipientMemberID: member}, "", "message_recipients_member_sequence"},
		"sender":    {MessageFilter{SenderMemberID: member}, "", "messages_by_sender_sequence"},
		"mention":   {MessageFilter{MentionsMemberID: member}, "", "message_mentions_by_target"},
		"involving": {MessageFilter{InvolvingMemberID: member}, "", "message_recipients_member_sequence"},
		"search":    {MessageFilter{Text: "word"}, `"word"`, "messages_fts"},
	} {
		t.Run(name, func(t *testing.T) {
			filter := test.filter
			filter.Limit = 20
			query, args := historyQuerySQL(filter, test.text)
			plan := explainPlan(t, room, query, args)
			if !strings.Contains(plan, test.index) {
				t.Fatalf("plan does not use %s:\n%s", test.index, plan)
			}
			for _, line := range strings.Split(plan, "\n") {
				if strings.HasPrefix(line, "SCAN m ") || strings.HasPrefix(line, "SCAN messages ") {
					t.Fatalf("plan scans the messages table:\n%s", plan)
				}
			}
		})
	}
	newest := explainPlan(t, room, `SELECT a.attachment_id FROM message_attachments a INDEXED BY message_attachments_by_sequence JOIN messages m ON m.message_id=a.message_id WHERE a.removed_at_us IS NULL ORDER BY a.accepted_sequence DESC, a.attachment_id DESC LIMIT 21`, nil)
	if strings.Contains(newest, "TEMP B-TREE") {
		t.Fatalf("newest order sorts:\n%s", newest)
	}
}

func explainPlan(t *testing.T, room *roomFixture, query string, args []any) string {
	t.Helper()
	rows, err := room.store.DB().QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	return strings.Join(lines, "\n")
}

// The attachments total counts the attachments the viewer can read: room
// channels and the viewer's own private mail channel, never another member's.
func TestAttachmentTotalsLeaveOutOtherMembersPrivateMail(t *testing.T) {
	room := newRoomFixture(t)
	mine := mustAttachAgent(t, room, "scaleroom-att-a")
	other := mustAttachAgent(t, room, "scaleroom-att-b")
	db := room.store.DB()
	add := func(channel, tag string, size int) {
		t.Helper()
		message := mustGenerateID(t, "msg")
		if _, err := db.Exec(`INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,(SELECT coalesce(max(accepted_sequence),0)+1 FROM messages),?,?,'text/plain','x','normal',1)`, message, room.boot.Human.ID, channel); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO message_attachments(attachment_id,message_id,position,file_name,media_type,size_bytes,sha256,accepted_sequence) VALUES(?,?,0,?,'text/plain',?,zeroblob(32),(SELECT accepted_sequence FROM messages WHERE message_id=?))`, mustGenerateID(t, "att"), message, tag, size, message); err != nil {
			t.Fatal(err)
		}
	}
	privateOf := func(member string) string {
		t.Helper()
		var id string
		err := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
			var e error
			id, e = room.repo.ensurePrivateChannelTx(room.ctx, tx, member)
			return e
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	add(room.boot.Global.ID, "room", 10)
	myChannel := privateOf(mine.Member.ID)
	otherChannel := privateOf(other.Member.ID)
	add(myChannel, "mine", 100)
	add(otherChannel, "theirs", 1000)
	deleted, err := room.repo.CreateChannel(room.ctx, room.actor, "attachment-totals-deleted", "deleted", "")
	if err != nil {
		t.Fatal(err)
	}
	add(deleted.Channel.ID, "mine-deleted", 10000)
	// A logically deleted channel still owns rows until its purge resumes.
	if _, err := db.Exec("INSERT INTO channel_deletions(channel_id, started_at_us) VALUES (?, 1)", deleted.Channel.ID); err != nil {
		t.Fatal(err)
	}
	myViewer := EventViewer{MemberID: mine.Member.ID, Kind: ViewerAgent}
	for _, test := range []struct {
		name    string
		viewer  EventViewer
		channel string
		query   string
		count   int64
		bytes   string
	}{
		{"own mail", myViewer, "", "", 2, "110"},
		{"other viewer", EventViewer{MemberID: other.Member.ID, Kind: ViewerAgent}, "", "", 2, "1010"},
		{"room only", EventViewer{}, "", "", 1, "10"},
		{"service", EventViewer{MemberID: mine.Member.ID, Kind: ViewerService}, "", "", 1, "10"},
		{"readable channel", myViewer, myChannel, "", 1, "100"},
		{"unreadable channel", myViewer, otherChannel, "", 0, "0"},
		{"deleted channel", myViewer, deleted.Channel.ID, "", 0, "0"},
		{"search", myViewer, "", "MINE", 1, "100"},
	} {
		t.Run(test.name, func(t *testing.T) {
			page, err := room.repo.ListAttachments(room.ctx, AttachmentFilter{
				Order: "newest", Limit: 10, Viewer: test.viewer, ChannelID: test.channel, Query: test.query,
			})
			if err != nil || page.TotalCount != test.count || page.TotalBytes != test.bytes || int64(len(page.Entries)) != test.count {
				t.Fatalf("total %d / %s bytes, %d entries, %v; want %d / %s", page.TotalCount, page.TotalBytes, len(page.Entries), err, test.count, test.bytes)
			}
		})
	}
}

func TestAttachmentTotalsQueryDoesNotWalkHistory(t *testing.T) {
	room := newRoomFixture(t)
	viewer := EventViewer{MemberID: room.boot.Human.ID, Kind: ViewerPerson}
	for _, channel := range []string{"", room.boot.Global.ID} {
		query, args := attachmentTotalsQuery(viewer, channel)
		plan := explainPlan(t, room, query, args)
		if !strings.Contains(plan, "channel_attachment_totals") {
			t.Fatalf("totals plan doesn't read the tally:\n%s", plan)
		}
		for line := range strings.SplitSeq(plan, "\n") {
			op, detail, _ := strings.Cut(line, " ")
			if op == "SCAN" || op == "SEARCH" {
				table, _, _ := strings.Cut(detail, " ")
				switch table {
				case "channel_attachment_totals", "c", "cd":
					// The tally and the channel visibility metadata.
				default:
					t.Fatalf("totals plan reads %s:\n%s", table, plan)
				}
			}
		}
		if channel != "" && !strings.Contains(plan, "SEARCH channel_attachment_totals USING PRIMARY KEY (channel_id=?)") {
			t.Fatalf("single-channel totals do not use the primary key:\n%s", plan)
		}
	}
}

// A driver that cuts its own rows at one page plus one still gives the exact
// page when another filter removes the first rows it gathered (R-13).
func TestHistoryDriversCutAtAPageWithoutLosingFilteredMatches(t *testing.T) {
	room := newRoomFixture(t)
	involved, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/x", Value: "involved"}, "Involved", "")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/x", Value: "other"}, "Other", "")
	if err != nil {
		t.Fatal(err)
	}
	db := room.store.DB()
	var urgent []int64
	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("msg_%026x", i)
		seq := int64(1000000 + i)
		priority := "low"
		if i > 9 {
			priority = "urgent"
			urgent = append(urgent, seq)
		}
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,?,?,?,'text/plain','x',?,?)`, []any{id, seq, other.ID, room.boot.Global.ID, priority, i}},
			{`INSERT INTO message_recipients(message_id,recipient_member_id,accepted_sequence) VALUES(?,?,?)`, []any{id, involved.ID, seq}},
			{`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us,accepted_sequence) VALUES(?,0,0,5,'member',?,'author',1,(SELECT accepted_sequence FROM messages WHERE message_id=?1))`, []any{id, involved.ID}},
			{`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us,accepted_sequence) VALUES(?,1,6,5,'member',?,'author',1,(SELECT accepted_sequence FROM messages WHERE message_id=?1))`, []any{id, involved.ID}},
		} {
			if _, err := db.Exec(statement.query, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, filter := range map[string]MessageFilter{
		"involving": {InvolvingMemberID: involved.ID},
		"mention":   {MentionsMemberID: involved.ID},
	} {
		for _, backward := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s backward=%v", name, backward), func(t *testing.T) {
				filter := filter
				filter.Priority, filter.Limit = "urgent", 2
				want := urgent[:2]
				if backward {
					latest := int64(1 << 40)
					filter.AtOrBeforeSequence = &latest
					want = urgent[1:]
				}
				page, err := room.repo.ListMessages(room.ctx, filter)
				if err != nil || !page.HasMore || len(page.Messages) != 2 || page.Messages[0].AcceptedSequence != want[0] || page.Messages[1].AcceptedSequence != want[1] {
					t.Fatalf("page = %+v, %v; want %v with more", page, err, want)
				}
			})
		}
	}
}

// A report that carries a rebind is a change even when nothing else differs
// (room.md R-1).
func TestWorkerReportWithARebindAppendsAStateEvent(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "scaleroom-rebind")
	host, actor := installWorkerHost(t, room)
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, validWorkerReport()); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, validWorkerReport()); err != nil {
		t.Fatal(err)
	}
	if got := countEvents(t, room, "worker.state"); got != 1 {
		t.Fatalf("worker.state events = %d, want 1", got)
	}
	// The member's current conversation is the one the rebind names, so the
	// rebind is accepted as a replay of an applied command.
	var namespace, value string
	if err := room.store.DB().QueryRow(`SELECT connector_namespace,connector_subject_value FROM agent_members WHERE member_id=?`, agent.Member.ID).Scan(&namespace, &value); err != nil {
		t.Fatal(err)
	}
	command := mustGenerateID(t, "cmd")
	if _, err := room.store.DB().Exec(`INSERT INTO worker_commands(command_id,member_id,kind,args_json,sender_kind,idempotency_key,state,created_at_us,updated_at_us) VALUES(?,?,'clear','{}','operator','rebind-key','pending',1,1)`, command, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	host.Adapters = map[string]string{"test-adapter": namespace}
	report := validWorkerReport()
	report.Rebind = &WorkerRebind{CommandID: command, Subject: WorkerSubject{Namespace: namespace, Value: value}}
	if err := room.repo.PutWorkerReport(room.ctx, actor, host, agent.Member.ID, report); err != nil {
		t.Fatal(err)
	}
	if got := countEvents(t, room, "worker.state"); got != 2 {
		t.Fatalf("worker.state events after a rebind = %d, want 2", got)
	}
}

// R-14: an attachment is admitted with its message's accepted sequence, so the
// list can walk by sequence without joining messages.
func TestAttachmentAdmissionStoresTheMessageSequence(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "scaleroom-att-seq", []string{room.boot.Human.ID})
	request.Attachments = []StagedAttachment{stage(t, room, "a.log", []byte("abc")), stage(t, room, "b.log", []byte("de"))}
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err != nil {
		t.Fatal(err)
	}
	db := room.store.DB()
	if got := queryCount(t, db, "SELECT count(*) FROM message_attachments"); got != 2 {
		t.Fatalf("attachments = %d", got)
	}
	if got := queryCount(t, db, "SELECT count(*) FROM message_attachments a JOIN messages m USING(message_id) WHERE a.accepted_sequence = m.accepted_sequence AND a.accepted_sequence > 0"); got != 2 {
		t.Fatalf("attachments carrying their message's sequence = %d, want 2", got)
	}
}

// Filters that the mention driver does not own sit inside its cut: when six
// messages mention X and only one was sent by Y, mentions=X with involving=Y
// finds it whichever end of the history it is at, in either page direction.
func TestMentionDriverCutKeepsTheInvolvingMatch(t *testing.T) {
	room := newRoomFixture(t)
	mentioned, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/x", Value: "mentioned"}, "Mentioned", "")
	if err != nil {
		t.Fatal(err)
	}
	sender, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/x", Value: "sender"}, "Sender", "")
	if err != nil {
		t.Fatal(err)
	}
	db := room.store.DB()
	for i := 1; i <= 6; i++ {
		id := fmt.Sprintf("msg_%026x", i)
		from := room.boot.Human.ID
		if i == 1 || i == 6 {
			from = sender.ID
		}
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO messages(message_id,accepted_sequence,sender_member_id,channel_id,content_format,content_text,priority,created_at_us) VALUES(?,?,?,?,'text/plain','x','normal',?)`, []any{id, 1000000 + i, from, room.boot.Global.ID, i}},
			{`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us,accepted_sequence) VALUES(?,0,0,5,'member',?,'author',1,(SELECT accepted_sequence FROM messages WHERE message_id=?1))`, []any{id, mentioned.ID}},
		} {
			if _, err := db.Exec(statement.query, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	latest := int64(1 << 40)
	for _, backward := range []bool{false, true} {
		filter := MessageFilter{MentionsMemberID: mentioned.ID, InvolvingMemberID: sender.ID, Limit: 2}
		if backward {
			filter.AtOrBeforeSequence = &latest
		}
		page, err := room.repo.ListMessages(room.ctx, filter)
		if err != nil || page.HasMore || len(page.Messages) != 2 || page.Messages[0].AcceptedSequence+page.Messages[1].AcceptedSequence != 2000007 {
			t.Fatalf("backward=%v: page = %+v, %v; want both of the sender's messages and no more", backward, page, err)
		}
	}
}

// A room whose floor was raised before pruning existed holds old events at or
// below it. The pass takes those too, keeps what is newer than the retention
// window, keeps each service's newest runtime event, and never lowers the floor
// (SCALEFLOOR B-1, B-2).
func TestPruneTakesOldEventsBelowTheFloor(t *testing.T) {
	room := longLeaseRoom(t)
	service := mustGenerateID(t, "svc")
	err := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
		return room.repo.appendEvent(room.ctx, tx, Actor{}, "service.runtime.updated", "service", service, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	addEvents(t, room, 1500)
	room.clock.Advance(4 * 24 * time.Hour)
	middle := addEvents(t, room, 3)
	// The floor sits at the middle event: the 1,500 old events and one of the
	// middle ones are at or below it.
	if err := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error { return storage.RaiseProjectSequenceFloor(room.ctx, tx, middle) }); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(4 * 24 * time.Hour)
	addEvents(t, room, 2)
	db := room.store.DB()
	if err := room.repo.Prune(room.ctx); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, db, `SELECT count(*) FROM durable_events WHERE committed_at_us < ? AND event_type<>'service.runtime.updated'`, 0, room.clock.Now().Add(-7*24*time.Hour).UnixMicro())
	assertCountArgs(t, db, `SELECT count(*) FROM durable_events WHERE event_type='service.runtime.updated' AND affected_entity_id=?`, 1, service)
	assertCountArgs(t, db, `SELECT count(*) FROM durable_events WHERE sequence>=? AND sequence<=?`, 1, middle, middle)
	floor, _, err := room.repo.PublicEventBounds(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if floor < middle {
		t.Fatalf("floor = %d lowered below %d", floor, middle)
	}
}

// A prefix of a thousand kept events (each service's newest runtime event)
// doesn't hide the expired events behind it: they go in the same pass, which
// still ends.
func TestPruneReachesExpiredEventsBehindAPrefixOfKeptOnes(t *testing.T) {
	room := longLeaseRoom(t)
	err := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
		for i := 0; i < pruneBatchRows; i++ {
			if err := room.repo.appendEvent(room.ctx, tx, Actor{}, "service.runtime.updated", "service", fmt.Sprintf("svc_%026d", i), nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	addEvents(t, room, 3)
	room.clock.Advance(8 * 24 * time.Hour)
	addEvents(t, room, 1)
	if err := room.repo.Prune(room.ctx); err != nil {
		t.Fatal(err)
	}
	db := room.store.DB()
	assertCount(t, db, `SELECT count(*) FROM durable_events WHERE event_type='config.changed'`, 1)
	assertCount(t, db, `SELECT count(*) FROM durable_events WHERE event_type='service.runtime.updated'`, pruneBatchRows)
}

// Kept events at the edges of a batch: all kept, none kept, and kept events
// inside and across the 1,000-row boundary. Each pass ends, removes every
// expired ordinary event, keeps each service's newest runtime event, and leaves
// the floor where the events it took put it (and never lower).
func TestPruneKeptEventsAtBatchBoundaries(t *testing.T) {
	for _, test := range []struct {
		name            string
		before, between int // expired ordinary events before the kept ones, and after them
		kept            int
	}{
		{"all kept", 0, 0, 3},
		{"none kept", 1500, 0, 0},
		{"kept ends the first batch", 997, 600, 3},
		{"kept inside the first batch", 400, 1200, 5},
		{"kept spans the boundary", 999, 1200, 4},
		{"a thousand kept first", 0, 2100, pruneBatchRows},
	} {
		t.Run(test.name, func(t *testing.T) {
			room := longLeaseRoom(t)
			db := room.store.DB()
			addEvents(t, room, test.before)
			err := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error {
				for i := 0; i < test.kept; i++ {
					if err := room.repo.appendEvent(room.ctx, tx, Actor{}, "service.runtime.updated", "service", fmt.Sprintf("svc_%026d", i), nil); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			last := addEvents(t, room, test.between)
			// A floor in the middle of the old events, as in a room that had one before pruning.
			floorBefore := last / 2
			if err := room.repo.withWrite(room.ctx, func(tx *sql.Tx) error { return storage.RaiseProjectSequenceFloor(room.ctx, tx, floorBefore) }); err != nil {
				t.Fatal(err)
			}
			room.clock.Advance(8 * 24 * time.Hour)
			fresh := addEvents(t, room, 1)
			if err := room.repo.Prune(room.ctx); err != nil {
				t.Fatal(err)
			}
			assertCountArgs(t, db, `SELECT count(*) FROM durable_events WHERE event_type<>'service.runtime.updated' AND sequence<?`, 0, fresh)
			assertCount(t, db, `SELECT count(*) FROM durable_events WHERE event_type='service.runtime.updated'`, test.kept)
			assertCountArgs(t, db, `SELECT count(*) FROM durable_events WHERE sequence=?`, 1, fresh)
			floor, _, err := room.repo.PublicEventBounds(room.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if floor < floorBefore {
				t.Fatalf("floor lowered from %d to %d", floorBefore, floor)
			}
			if test.before+test.between > 0 && floor >= fresh {
				t.Fatalf("floor %d reached the fresh event %d", floor, fresh)
			}
		})
	}
}
