package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

// countingQueryer counts the statements a read runs and records their texts.
type countingQueryer struct {
	db    queryer
	texts []string
	args  [][]any
}

func (c *countingQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.texts, c.args = append(c.texts, query), append(c.args, args)
	return c.db.QueryContext(ctx, query, args...)
}

func (c *countingQueryer) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	c.texts, c.args = append(c.texts, query), append(c.args, args)
	return c.db.QueryRowContext(ctx, query, args...)
}

func (c *countingQueryer) distinct() []string {
	seen := map[string]bool{}
	for _, text := range c.texts {
		seen[text] = true
	}
	out := make([]string, 0, len(seen))
	for text := range seen {
		out = append(out, text)
	}
	sort.Strings(out)
	return out
}

type pageRoom struct {
	*roomFixture
	agents []AgentAttachment
	ids    []string
}

// newPageRoom sends n messages to five agents. rich adds, to every message,
// three attachments (one removed), 60 emoji with four reactors each (the
// viewer among them), a member mention and a deleted-channel mention. Every
// message carries an open question batch for the human.
func newPageRoom(t *testing.T, n int, rich bool) *pageRoom {
	t.Helper()
	room := newRoomFixture(t)
	pr := &pageRoom{roomFixture: room}
	var recipients []string
	for i := 0; i < 5; i++ {
		agent := mustAttachAgent(t, room, fmt.Sprintf("page-agent-%d", i))
		pr.agents = append(pr.agents, agent)
		recipients = append(recipients, agent.Member.ID)
	}
	sort.Strings(recipients)
	db := room.store.DB()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	questions, _ := json.Marshal([]Question{{ID: "q1", Prompt: "Which?", Choices: []QuestionChoice{{ID: "a", Label: "A"}, {ID: "b", Label: "B", Recommended: true}}}})
	for i := 0; i < n; i++ {
		result := mustSend(t, room, basicMessageRequest(room, fmt.Sprintf("page-%d", i), recipients))
		id, seq := result.Message.ID, result.Message.AcceptedSequence
		pr.ids = append(pr.ids, id)
		exec(`INSERT INTO question_batches(message_id,answerer_member_id,state,questions_json,created_sequence) VALUES(?,?,'open',?,?)`, id, room.boot.Human.ID, string(questions), seq)
		if !rich {
			continue
		}
		for p := 0; p < 3; p++ {
			removed, by := any(nil), any(nil)
			if p == 2 {
				removed, by = int64(5), room.boot.Human.ID
			}
			exec(`INSERT INTO message_attachments(attachment_id,message_id,position,file_name,media_type,size_bytes,sha256,removed_at_us,removed_by_member_id,accepted_sequence) VALUES(?,?,?,?,?,?,?,?,?,?)`,
				mustGenerateID(t, "att"), id, p, fmt.Sprintf("file-%d.txt", p), "text/plain", 10+p, make([]byte, 32), removed, by, seq)
		}
		reactors := []string{room.boot.Human.ID, pr.agents[0].Member.ID, pr.agents[1].Member.ID, pr.agents[2].Member.ID}
		for e := 0; e < 60; e++ {
			for k, who := range reactors {
				exec(`INSERT INTO message_reactions(message_id,member_id,emoji,created_at_us,event_sequence) VALUES(?,?,?,?,1)`, id, who, fmt.Sprintf("e%02d", e), 1000+e*10+k)
			}
		}
		exec(`INSERT INTO message_reaction_state(message_id,sequence) VALUES(?,7)`, id)
		exec(`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us,accepted_sequence) VALUES(?,0,0,2,'member',?,'author',1,?)`, id, pr.agents[0].Member.ID, seq)
		exec(`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us,accepted_sequence) VALUES(?,1,3,2,'channel',?,'author',1,?)`, id, mustGenerateID(t, "chn"), seq)
	}
	return pr
}

func (pr *pageRoom) tx(t *testing.T) *sql.Tx {
	t.Helper()
	tx, err := pr.store.DB().BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

type pageRead struct {
	name string
	run  func(t *testing.T, pr *pageRoom, db queryer, limit int) error
}

func pageReads() []pageRead {
	person := func(pr *pageRoom) EventViewer { return EventViewer{MemberID: pr.boot.Human.ID, Kind: ViewerPerson} }
	return []pageRead{
		{"channel page", func(t *testing.T, pr *pageRoom, db queryer, limit int) error {
			_, err := listMessages(context.Background(), db, MessageFilter{Limit: limit, Viewer: person(pr)})
			return err
		}},
		{"involving page", func(t *testing.T, pr *pageRoom, db queryer, limit int) error {
			_, err := listMessages(context.Background(), db, MessageFilter{Limit: limit, InvolvingMemberID: pr.agents[0].Member.ID, Viewer: person(pr)})
			return err
		}},
		{"search page", func(t *testing.T, pr *pageRoom, db queryer, limit int) error {
			filter := MessageFilter{Limit: limit, Text: "message", Viewer: person(pr)}
			page, err := listMessages(context.Background(), db, filter)
			if err != nil {
				return err
			}
			expression, err := searchExpression(filter.Text)
			if err != nil {
				return err
			}
			return searchExcerpts(context.Background(), db, expression, page.Messages, 200)
		}},
		{"inbox page", func(t *testing.T, pr *pageRoom, db queryer, limit int) error {
			_, err := pr.repo.listInbox(context.Background(), db, pr.agents[0].Member.ID, InboxFilter{Limit: limit})
			return err
		}},
		{"question batch page", func(t *testing.T, pr *pageRoom, db queryer, limit int) error {
			_, err := pr.repo.listQuestionBatches(context.Background(), db, QuestionBatchFilter{Viewer: person(pr), AnswererMemberID: pr.boot.Human.ID, State: QuestionBatchOpen, Limit: limit})
			return err
		}},
	}
}

// A-1 (QP-1) and A-4 (QP-5): a page costs at most 12 statements however many
// messages and however much each carries, and the statement texts don't vary.
func TestMessagePageStatementCountIsFixed(t *testing.T) {
	type variant struct {
		n    int
		rich bool
	}
	variants := []variant{{1, false}, {50, false}, {100, false}, {1, true}, {50, true}, {100, true}}
	for _, read := range pageReads() {
		t.Run(read.name, func(t *testing.T) {
			counts := map[variant]int{}
			texts := map[variant][]string{}
			for _, v := range variants {
				pr := newPageRoom(t, v.n, v.rich)
				counter := &countingQueryer{db: pr.tx(t)}
				if err := read.run(t, pr, counter, 100); err != nil {
					t.Fatalf("%+v: %v", v, err)
				}
				counts[v], texts[v] = len(counter.texts), counter.distinct()
				t.Logf("%+v: %d statements", v, counts[v])
				if counts[v] > 12 {
					t.Fatalf("%+v: %d statements, want at most 12", v, counts[v])
				}
			}
			for _, v := range variants[1:] {
				if counts[v] != counts[variants[0]] {
					t.Fatalf("statement counts differ: %+v = %d, %+v = %d", variants[0], counts[variants[0]], v, counts[v])
				}
				if !reflect.DeepEqual(texts[v], texts[variants[0]]) {
					t.Fatalf("statement texts differ between %+v and %+v", variants[0], v)
				}
			}
		})
	}
}

// A-2 (QP-2): a page carries what the per-message loaders gave, field for field,
// for an empty viewer, a person and an agent.
func TestMessagePageMatchesPerMessageLoaders(t *testing.T) {
	pr := newPageRoom(t, 12, true)
	for _, viewer := range []struct {
		name string
		id   string
	}{{"empty", ""}, {"person", pr.boot.Human.ID}, {"agent", pr.agents[1].Member.ID}, {"agent who did not react", pr.agents[4].Member.ID}} {
		t.Run(viewer.name, func(t *testing.T) {
			tx := pr.tx(t)
			page, err := listMessages(context.Background(), tx, MessageFilter{Limit: 100, Viewer: EventViewer{MemberID: viewer.id, Kind: ViewerPerson}})
			if err != nil || len(page.Messages) != 12 {
				t.Fatalf("page: %d messages, %v", len(page.Messages), err)
			}
			for _, got := range page.Messages {
				want, err := legacyLoadMessage(context.Background(), tx, viewer.id, got.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					g, _ := json.Marshal(got)
					w, _ := json.Marshal(want)
					t.Fatalf("message %s differs\n got  %s\n want %s", got.ID, g, w)
				}
			}
			for _, m := range page.Messages {
				for _, summary := range m.Reactions.Items {
					if want := viewer.id == pr.boot.Human.ID || viewer.id == pr.agents[1].Member.ID; summary.ReactedByCaller != want {
						t.Fatalf("viewer %s: reacted_by_caller = %v on %s, want %v", viewer.name, summary.ReactedByCaller, summary.Emoji, want)
					}
				}
			}
			// The single read is the same code with a page of one.
			one, err := loadMessage(context.Background(), tx, viewer.id, page.Messages[3].ID)
			if err != nil || !reflect.DeepEqual(one, page.Messages[3]) {
				t.Fatalf("single read differs: %v", err)
			}
		})
	}
	// A message with nothing attached keeps today's nil and empty lists.
	plain := newPageRoom(t, 3, false)
	tx := plain.tx(t)
	page, err := listMessages(context.Background(), tx, MessageFilter{Limit: 10, Viewer: EventViewer{MemberID: plain.boot.Human.ID, Kind: ViewerPerson}})
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range page.Messages {
		want, err := legacyLoadMessage(context.Background(), tx, plain.boot.Human.ID, got.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("plain message %s differs: %v", got.ID, err)
		}
	}
}

func TestInboxAndQuestionBatchPagesMatchPerMessageLoaders(t *testing.T) {
	pr := newPageRoom(t, 9, true)
	tx := pr.tx(t)
	inbox, err := pr.repo.listInbox(context.Background(), tx, pr.agents[0].Member.ID, InboxFilter{Limit: 100})
	if err != nil || len(inbox.Messages) != 9 {
		t.Fatalf("inbox: %d, %v", len(inbox.Messages), err)
	}
	for _, got := range inbox.Messages {
		want, err := legacyLoadMessage(context.Background(), tx, pr.agents[0].Member.ID, got.ID)
		if err != nil {
			t.Fatal(err)
		}
		complete := got.Complete
		want.Complete = complete
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("inbox message %s differs", got.ID)
		}
	}
	batches, err := pr.repo.listQuestionBatches(context.Background(), tx, QuestionBatchFilter{Viewer: EventViewer{MemberID: pr.boot.Human.ID, Kind: ViewerPerson}, AnswererMemberID: pr.boot.Human.ID, State: QuestionBatchOpen, Limit: 100})
	if err != nil || len(batches.Items) != 9 {
		t.Fatalf("batches: %d, %v", len(batches.Items), err)
	}
	for _, got := range batches.Items {
		want, err := legacyLoadMessage(context.Background(), tx, pr.boot.Human.ID, got.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("batch message %s differs: %v", got.ID, err)
		}
	}
}

// QP-4: a mention of an unknown member fails the whole read as ErrInvariant,
// as the per-message loader did.
func TestMessagePageFailsWholeOnAnInvariantError(t *testing.T) {
	pr := newPageRoom(t, 4, false)
	if _, err := pr.store.DB().Exec(`INSERT INTO message_mentions(message_id,position,start,length,kind,target_id,source,created_at_us,accepted_sequence) VALUES(?,0,0,2,'member',?,'author',1,1)`, pr.ids[2], mustGenerateID(t, "mem")); err != nil {
		t.Fatal(err)
	}
	_, err := listMessages(context.Background(), pr.tx(t), MessageFilter{Limit: 10})
	if !errors.Is(err, ErrInvariant) {
		t.Fatalf("page err = %v, want ErrInvariant", err)
	}
	if _, err := legacyLoadMessage(context.Background(), pr.tx(t), "", pr.ids[2]); !errors.Is(err, ErrInvariant) {
		t.Fatalf("per-message err = %v, want ErrInvariant", err)
	}
}

// A-3 (QP-3): a write between the page query and its lookups isn't seen by any
// message of the page.
func TestMessagePageReadsOneSnapshot(t *testing.T) {
	pr := newPageRoom(t, 6, false)
	hook := func() {
		for _, id := range pr.ids {
			if _, err := pr.store.DB().Exec(`UPDATE message_receipts SET seen_at_us=5 WHERE message_id=?`, id); err != nil {
				t.Error(err)
			}
			if _, err := pr.store.DB().Exec(`INSERT INTO message_reactions(message_id,member_id,emoji,created_at_us,event_sequence) VALUES(?,?,'x',9,1)`, id, pr.boot.Human.ID); err != nil {
				t.Error(err)
			}
			if _, err := pr.store.DB().Exec(`INSERT OR REPLACE INTO message_reaction_state(message_id,sequence) VALUES(?,3)`, id); err != nil {
				t.Error(err)
			}
		}
	}
	page, err := listMessages(context.Background(), pr.tx(t), MessageFilter{Limit: 10, Viewer: EventViewer{MemberID: pr.boot.Human.ID, Kind: ViewerPerson}}, hook)
	if err != nil || len(page.Messages) != 6 {
		t.Fatalf("page: %d, %v", len(page.Messages), err)
	}
	for _, m := range page.Messages {
		if len(m.Reactions.Items) != 0 || m.Reactions.Sequence != 0 {
			t.Fatalf("message %s shows a reaction written after the page query: %+v", m.ID, m.Reactions)
		}
		for _, state := range m.ReadState {
			if state.SeenAt != nil {
				t.Fatalf("message %s shows a receipt written after the page query", m.ID)
			}
		}
	}
	var seen int
	if err := pr.store.DB().QueryRow(`SELECT count(*) FROM message_receipts WHERE seen_at_us=5`).Scan(&seen); err != nil || seen == 0 {
		t.Fatalf("the hook's write didn't happen: %d %v", seen, err)
	}
}

// A-5 (MS-1, MS-2): listing members costs the same statements whatever the
// number of live sessions and members, and gives what the per-member
// projection gave.
func TestMemberListStatementCountIsFixed(t *testing.T) {
	type variant struct{ sessions, members int }
	counts := map[variant]int{}
	for _, v := range []variant{{1, 3}, {20, 3}, {1, 40}, {20, 40}} {
		room := newRoomFixture(t)
		for i := 0; i < v.members; i++ {
			mustAttachAgent(t, room, fmt.Sprintf("list-agent-%d", i))
		}
		agentsOf := func() []Member {
			var agents []Member
			room.repo.mu.Lock()
			all, err := room.repo.listMembersLocked(room.ctx, room.store.DB())
			room.repo.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range all {
				if m.Kind == MemberAgent {
					agents = append(agents, m)
				}
			}
			return agents
		}()
		// A paused agent, a managed one, and two with worker reports (limits
		// and background tasks) so the batched projection is compared in full.
		if _, err := room.store.DB().Exec(`UPDATE agent_members SET mail_paused=1 WHERE member_id=?`, agentsOf[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := room.store.DB().Exec(`UPDATE agent_members SET control_mode='managed' WHERE member_id IN (?,?)`, agentsOf[1].ID, agentsOf[2].ID); err != nil {
			t.Fatal(err)
		}
		host, hostActor := installWorkerHost(t, room)
		host.Adapters = map[string]string{"claude-stream-json": "x"}
		resets := room.clock.Now().Add(time.Hour)
		model, effort, reason := "model-x", "high", "Sign in again"
		idle := "idle"
		for i, report := range []WorkerReport{
			{Adapter: "claude-stream-json", State: "running", SubState: &idle, Model: &model, Effort: &effort, BackgroundTasks: 3,
				Context: &WorkerContext{UsedTokens: 10}, Limits: []RuntimeLimitWindow{{BucketID: "claude", Slot: "five_hour", Kind: "five_hour", WindowMinutes: 300, UsedPercent: 12.5, ResetsAt: &resets, ObservedAt: room.clock.Now().Add(-15*time.Minute - 30*time.Second), Source: "test"}}},
			{Adapter: "claude-stream-json", State: "needs_you", Reason: &reason, Limits: []RuntimeLimitWindow{}},
		} {
			if err := room.repo.PutWorkerReport(room.ctx, hostActor, host, agentsOf[1+i].ID, report); err != nil {
				t.Fatal(err)
			}
		}
		for i := 1; i < v.sessions; i++ {
			if _, err := room.repo.IssueOperatorSession(room.ctx, true, session.HumanKey{Client: "wcl_list", Tab: fmt.Sprintf("%032x", i)}); err != nil {
				t.Fatal(err)
			}
		}
		counter := &countingQueryer{db: room.store.DB()}
		room.repo.mu.Lock()
		members, err := room.repo.listMembersLocked(room.ctx, counter)
		room.repo.mu.Unlock()
		if err != nil || len(members) < v.members {
			t.Fatalf("%+v: %d members, %v", v, len(members), err)
		}
		counts[v] = len(counter.texts)
		t.Logf("%+v: %d statements", v, counts[v])
		legacy := legacyListMembers(t, room)
		if !reflect.DeepEqual(members, legacy) {
			t.Fatalf("%+v: the member list differs from the per-member projection", v)
		}
	}
	first := counts[variant{1, 3}]
	for v, n := range counts {
		if n != first {
			t.Fatalf("statement counts differ: %+v = %d, {1 3} = %d (%v)", v, n, first, counts)
		}
	}
	if first > 6 {
		t.Fatalf("%d statements to list members", first)
	}
}

// legacyListMembers is the member list as the per-member projection built it.
func legacyListMembers(t *testing.T, room *roomFixture) []Member {
	t.Helper()
	room.repo.mu.Lock()
	defer room.repo.mu.Unlock()
	ctx, db := room.ctx, room.store.DB()
	rows, err := db.QueryContext(ctx, memberSelect+" WHERE m.status = 'active' AND m.kind <> 'system' ORDER BY m.created_at_us, m.member_id")
	if err != nil {
		t.Fatal(err)
	}
	var members []Member
	for rows.Next() {
		member, err := scanMember(rows)
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, member)
	}
	rows.Close()
	for i := range members {
		online := legacyOnline(t, room)
		members[i].Online = online[members[i].ID]
		member := &members[i]
		member.Presence = "offline"
		if member.Online {
			member.Presence = "online"
		}
		current := room.repo.sessions.CurrentAgent(member.ID)
		room.repo.live.mu.Lock()
		member.Activity = room.repo.live.memberActivityLocked(*member, current)
		member.Runtime = room.repo.live.memberRuntimeLocked(*member, current)
		member.ConnectorBuildState = room.repo.live.connectorBuildStateLocked(*member, current)
		room.repo.live.mu.Unlock()
		if member.Kind == MemberHuman {
			continue
		}
		member.ControlMode = "byoc"
		if err := db.QueryRowContext(ctx, `SELECT mail_paused, control_mode FROM agent_members WHERE member_id=?`, member.ID).Scan(&member.MailPaused, &member.ControlMode); err != nil {
			t.Fatal(err)
		}
		if member.Worker, err = legacyProjectWorker(ctx, db, member.ID, room.repo.now()); err != nil {
			t.Fatal(err)
		}
		room.repo.live.mu.Lock()
		room.repo.live.projectWorkerActivityLocked(member)
		room.repo.live.mu.Unlock()
	}
	return members
}

// legacyOnline is the per-session check the one-statement set replaced.
func legacyOnline(t *testing.T, room *roomFixture) map[string]bool {
	t.Helper()
	now := room.repo.clock.Now().UTC()
	online := map[string]bool{}
	for _, snapshot := range room.repo.sessions.Snapshots() {
		if snapshot.Status != session.StatusActive || !now.Before(snapshot.ExpiresAt) || snapshot.ServerInstanceID != room.repo.sessions.ServerInstanceID() || snapshot.ActingMemberID == "" {
			continue
		}
		var status string
		var epoch int64
		if err := room.store.DB().QueryRow("SELECT status, authority_epoch FROM members WHERE member_id = ?", snapshot.ActingMemberID).Scan(&status, &epoch); err != nil {
			t.Fatal(err)
		}
		if status != string(MemberActive) {
			continue
		}
		if snapshot.Role == session.RoleAgent {
			if epoch != snapshot.MemberEpoch || room.repo.sessions.CurrentAgent(snapshot.ActingMemberID) != snapshot.ID {
				continue
			}
		} else if snapshot.Role != session.RoleOperator {
			continue
		}
		online[snapshot.ActingMemberID] = true
	}
	return online
}

// The per-message loading this replaced goes far past the bound, so the count
// above does fail for it (A-1 fails before the fix).
func TestPerMessageLoadingExceedsThePageBound(t *testing.T) {
	pr := newPageRoom(t, 30, false)
	counter := &countingQueryer{db: pr.tx(t)}
	for _, id := range pr.ids {
		if _, err := legacyLoadMessage(context.Background(), counter, "", id); err != nil {
			t.Fatal(err)
		}
	}
	if len(counter.texts) <= 12 {
		t.Fatalf("the per-message loaders ran %d statements for 30 messages", len(counter.texts))
	}
}

// Every page statement reads the message tables through an index, not a scan.
func TestMessagePageStatementsUseIndexes(t *testing.T) {
	pr := newPageRoom(t, 20, true)
	counter := &countingQueryer{db: pr.tx(t)}
	if _, err := listMessages(context.Background(), counter, MessageFilter{Limit: 20, Viewer: EventViewer{MemberID: pr.boot.Human.ID, Kind: ViewerPerson}}); err != nil {
		t.Fatal(err)
	}
	ids := append([]string(nil), pr.ids...)
	raw, _ := json.Marshal(ids)
	for i, text := range counter.texts {
		if !strings.Contains(text, "json_each") {
			continue
		}
		rows, err := pr.store.DB().Query("EXPLAIN QUERY PLAN "+text, replaceArgs(counter.args[i], string(raw))...)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(detail, "SCAN") && !strings.Contains(detail, "json_each") && !strings.Contains(detail, "SUBQUERY") && !strings.HasPrefix(detail, "SCAN summaries") && !strings.HasPrefix(detail, "SCAN ranked") && !strings.HasPrefix(detail, "SCAN (subquery") {
				t.Fatalf("a page statement scans a table: %s\n%s", detail, text)
			}
		}
		rows.Close()
	}
}

// replaceArgs keeps non-ID arguments (the viewer) and swaps the ID array.
func replaceArgs(args []any, ids string) []any {
	out := make([]any, len(args))
	for i, a := range args {
		if s, ok := a.(string); ok && strings.HasPrefix(s, "[") {
			out[i] = ids
			continue
		}
		out[i] = a
	}
	return out
}

// A message that isn't there is ErrNotFound for the single read, as before.
func TestLoadMessageOfAnUnknownIDIsNotFound(t *testing.T) {
	pr := newPageRoom(t, 1, false)
	if _, err := loadMessage(context.Background(), pr.tx(t), "", mustGenerateID(t, "msg")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}
