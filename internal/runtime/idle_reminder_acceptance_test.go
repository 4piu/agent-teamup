//go:build acceptance

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

const (
	idleTestHostID   = "svc_00000000000000000000000000"
	idleTestAdapter  = "claude-stream-json"
	idleTestSubject  = "test-subject"
	idleTestQuestion = "Please confirm the scratch room result."
)

type reminderClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*reminderTimer
}

type reminderTimer struct {
	clock   *reminderClock
	at      time.Time
	run     func()
	stopped bool
}

func (c *reminderClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *reminderClock) after(d time.Duration, run func()) chat.LiveTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &reminderTimer{clock: c, at: c.now.Add(d), run: run}
	c.timers = append(c.timers, timer)
	return timer
}

func (timer *reminderTimer) Stop() bool {
	timer.clock.mu.Lock()
	defer timer.clock.mu.Unlock()
	active := !timer.stopped
	timer.stopped = true
	return active
}

func (c *reminderClock) advance(t *testing.T, d time.Duration) {
	t.Helper()
	target := c.Now().Add(d)
	for i := 0; i < 10000; i++ {
		c.mu.Lock()
		var next *reminderTimer
		for _, timer := range c.timers {
			if !timer.stopped && !timer.at.After(target) && (next == nil || timer.at.Before(next.at)) {
				next = timer
			}
		}
		if next == nil {
			c.now = target
			c.mu.Unlock()
			return
		}
		if next.at.After(c.now) {
			c.now = next.at
		}
		next.stopped = true
		c.mu.Unlock()
		next.run()
	}
	t.Fatal("room timers did not settle before target time")
}

type reminderHost struct {
	manager *session.Manager
	info    plugins.HostInfo
	id      string
}

func (h reminderHost) AuthenticateService(_ context.Context, key session.Credential) (plugins.ServiceSession, error) {
	s, err := h.manager.Authenticate(key)
	if err != nil {
		return plugins.ServiceSession{}, err
	}
	if s.Role != session.RoleService || s.ActingServiceID != h.info.ServiceID {
		return plugins.ServiceSession{}, plugins.ErrServiceSessionFence
	}
	return plugins.ServiceSession{Session: s, PluginID: h.info.PluginID, ServiceID: h.info.ServiceID, EnablementRevision: 1}, nil
}

func (h reminderHost) AuthenticateServiceFinalizer(ctx context.Context, key session.Credential) (plugins.ServiceSession, error) {
	return h.AuthenticateService(ctx, key)
}

func (h reminderHost) LookupService(ctx context.Context, key session.Credential) (plugins.ServiceSession, error) {
	return h.AuthenticateService(ctx, key)
}

func (h reminderHost) ServiceContext(ctx context.Context, key session.Credential) (plugins.ServiceContext, error) {
	s, err := h.AuthenticateService(ctx, key)
	return plugins.ServiceContext{ServiceID: s.ServiceID, EnablementRevision: s.EnablementRevision}, err
}

func (h reminderHost) HostBySession(id string) (plugins.HostInfo, bool) { return h.info, id == h.id }
func (h reminderHost) Host(id string) (plugins.HostInfo, bool)          { return h.info, id == h.info.ServiceID }
func (h reminderHost) ConnectedHosts() []plugins.HostInfo               { return []plugins.HostInfo{h.info} }

type reminderRoom struct {
	t                     *testing.T
	dir                   string
	projectID             string
	clock                 *reminderClock
	store                 *storage.Store
	repo                  *chat.Repository
	server                *httptest.Server
	host, operator        session.Issued
	human, channel, agent string
	agentSession          session.Issued
	generation            int
}

func newReminderRoom(t *testing.T) *reminderRoom {
	t.Helper()
	r := &reminderRoom{t: t, dir: t.TempDir(), projectID: runtimeTestProjectID, clock: &reminderClock{now: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)}}
	writeConfigFile(t, r.dir, "settings.json", `{"format_version":2,"excerpt_bytes":300}`)
	writeConfigFile(t, r.dir, "instructions/room.md", "Use the scratch room for the idle reminder test.")
	r.start()
	t.Cleanup(r.stop)
	return r
}

func (r *reminderRoom) start() {
	r.t.Helper()
	r.generation++
	instance := fmt.Sprintf("at459-test-%d", r.generation)
	config, err := openRoomConfig(configFolder(r.dir))
	r.check(err)
	r.store, err = storage.Open(r.projectID, filepath.Join(r.dir, "state", "room.sqlite3"))
	r.check(err)
	manager, err := session.NewManager(instance, session.Config{Clock: r.clock, LeaseDuration: 24 * time.Hour})
	r.check(err)
	r.repo, err = chat.New(r.t.Context(), r.store, manager, chat.Config{
		Clock: r.clock, Live: chat.LiveConfig{AfterFunc: r.clock.after}, SettingsHolder: config.holder,
		Instructions: providerInstructions{provider: config.provider},
	})
	r.check(err)
	config.repository = r.repo
	if r.human == "" {
		boot, err := r.repo.BootstrapProject(r.t.Context(), "Owner", "")
		r.check(err)
		r.human, r.channel = boot.Human.ID, boot.Global.ID
		r.check(r.repo.SyncInstructions(r.t.Context()))
	}
	r.operator, err = r.repo.IssueOperatorSession(r.t.Context(), true)
	r.check(err)
	r.host, err = manager.Issue(session.IssueRequest{Role: session.RoleService, ActingServiceID: idleTestHostID})
	r.check(err)
	r.exec(`INSERT OR IGNORE INTO plugin_enablements
		(plugin_id,component_kind,service_id,enabled,approved_registration_path,approved_registration_revision,revision,created_at_us,updated_at_us)
		VALUES('fixture.host','service',?,1,'/fixture/plugin.json',1,1,?,?)`,
		idleTestHostID, r.clock.Now().UnixMicro(), r.clock.Now().UnixMicro())
	r.exec(`INSERT INTO plugin_service_sessions
		(session_id,service_id,enablement_revision,server_instance_id,status,issued_at_us,last_renewed_at_us,expires_at_us)
		VALUES(?,?,1,?,'active',?,?,?)`, r.host.Session.ID, idleTestHostID, instance,
		r.host.Session.IssuedAt.UnixMicro(), r.host.Session.LastRenewedAt.UnixMicro(), r.host.Session.ExpiresAt.UnixMicro())
	r.exec(`INSERT INTO plugin_service_current_sessions(service_id,session_id) VALUES(?,?)
		ON CONFLICT(service_id) DO UPDATE SET session_id=excluded.session_id`, idleTestHostID, r.host.Session.ID)
	if r.generation == 1 {
		r.agent = r.addWorker("worker", "Worker")
	}
	attached, err := r.repo.ReattachAgentSession(r.t.Context(), chat.AgentSessionRequest{
		Subject: chat.AgentSubject{Namespace: idleTestSubject, Value: "worker"}, DisplayName: "Worker",
		AdapterID: idleTestAdapter, AdapterVersion: "1",
	})
	r.check(err)
	if attached.Member.ID != r.agent || attached.Member.ControlMode != "managed" {
		r.t.Fatalf("expected existing managed agent %s after start, got %s (%s)", r.agent, attached.Member.ID, attached.Member.ControlMode)
	}
	r.agentSession = attached.Issued

	host := reminderHost{manager: manager, id: r.host.Session.ID, info: plugins.HostInfo{
		ServiceID: idleTestHostID, PluginID: "fixture.host", DisplayName: "Fixture host",
		Adapters: []plugins.HostAdapter{{AdapterID: idleTestAdapter, AdapterVersion: "1", SubjectNamespace: idleTestSubject}},
	}}
	api, err := httpapi.New(httpapi.Config{Repository: r.repo, Config: config, HostDirectory: host, ServiceAuthentication: host})
	r.check(err)
	mux := http.NewServeMux()
	api.Register(mux)
	r.server = httptest.NewServer(mux)
}

func (r *reminderRoom) addWorker(conversation, name string) string {
	r.t.Helper()
	host := chat.HostRef{HostID: idleTestHostID, Adapters: map[string]string{idleTestAdapter: idleTestSubject}}
	args, err := json.Marshal(chat.AddExistingWorkerArgs{
		Host: idleTestHostID, Template: "worker", Adapter: idleTestAdapter,
		Conversation: conversation, DisplayName: name,
	})
	r.check(err)
	created, err := r.repo.CreateWorker(r.t.Context(), chat.ActorFromSession(r.operator.Session),
		chat.CreateWorkerRequest{Kind: "add_existing", Args: args, IdempotencyKey: conversation},
		chat.WorkerAdmission{Host: host, HostName: "Fixture host", ConnectedHosts: []chat.HostRef{host}, TemplateAdapter: idleTestAdapter})
	r.check(err)
	return created.MemberID
}

func (r *reminderRoom) stop() {
	if r.server == nil {
		return
	}
	r.server.Close()
	r.server = nil
	r.repo.BeginDrain()
	r.check(r.repo.ShutdownSessions(context.Background()))
	r.check(r.store.Close())
	// The terminated process cannot run any outstanding timers.
	r.clock.mu.Lock()
	r.clock.timers = nil
	r.clock.mu.Unlock()
}

func (r *reminderRoom) check(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *reminderRoom) exec(sql string, args ...any) {
	r.t.Helper()
	_, err := r.store.DB().Exec(sql, args...)
	r.check(err)
}

func (r *reminderRoom) request(method, path string, handle session.Credential, body any, status int) []byte {
	r.t.Helper()
	var buffer bytes.Buffer
	if body != nil {
		r.check(json.NewEncoder(&buffer).Encode(body))
	}
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.server.URL+path, &buffer)
	r.check(err)
	req.Header.Set("Authorization", session.AuthorizationScheme+" "+string(handle))
	req.Header.Set("Content-Type", "application/json")
	response, err := r.server.Client().Do(req)
	r.check(err)
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	r.check(err)
	if response.StatusCode != status {
		r.t.Fatalf("%s %s: status %d, want %d: %s", method, path, response.StatusCode, status, data)
	}
	return data
}

func (r *reminderRoom) reportBody(state string, subState, reason, count any) map[string]any {
	body := map[string]any{"adapter": idleTestAdapter, "state": state, "sub_state": subState, "reason": reason,
		"model": nil, "effort": nil, "context": nil, "autocompact": nil, "limits": []any{}, "resumes_at": nil, "app_process": nil, "reason_detail": nil, "recovering_since": nil}
	if count != nil {
		body["background_tasks"] = count
	}
	if state == "limited" {
		body["resumes_at"] = r.clock.Now().Add(12 * time.Hour).Format(time.RFC3339)
	}
	return body
}

func (r *reminderRoom) report(state string, subState, reason any, count int) {
	r.t.Helper()
	body := r.reportBody(state, subState, reason, count)
	if os.Getenv("TEAMUP_IDLE_REMINDER_LEGACY_REPORTS") == "1" && count == 0 {
		// Base-only diagnostic to reach the old room's timer path at zero.
		delete(body, "background_tasks")
	}
	r.worker(body, http.StatusNoContent)
}

func (r *reminderRoom) worker(body map[string]any, status int) []byte {
	r.t.Helper()
	return r.request(http.MethodPut, "/v1/hosts/self/workers/"+r.agent, r.host.Handle, body, status)
}

type reminderQuestion struct{ id, detail string }

func (r *reminderRoom) ask(key, recipient string, within time.Duration, author session.Issued) reminderQuestion {
	r.t.Helper()
	ms := within.Milliseconds()
	result, err := r.repo.SendMessage(r.t.Context(), chat.ActorFromSession(author.Session), chat.SendMessageRequest{
		IdempotencyKey: key, ChannelID: r.channel, RecipientIDs: []string{recipient}, ContentFormat: "text/plain",
		ContentText: idleTestQuestion, Priority: "normal", ReplyWithinMS: &ms,
	})
	r.check(err)
	msg := result.Message
	return reminderQuestion{msg.ID, fmt.Sprintf("message %s, due %s: %s", msg.ID, msg.ReplyBy.UTC().Format(time.RFC3339), idleTestQuestion)}
}

type reminderMail struct{ to, text string }

func (r *reminderRoom) mail(q reminderQuestion, want ...reminderMail) {
	r.t.Helper()
	rows, err := r.store.DB().Query(`SELECT mr.member_id, m.content_text FROM messages m
		JOIN message_receipts mr ON mr.message_id=m.message_id
		JOIN channels c ON c.channel_id=m.channel_id
		WHERE m.regarding_message_id=? AND c.kind='private_mail'
		ORDER BY m.accepted_sequence`, q.id)
	r.check(err)
	defer rows.Close()
	var got []reminderMail
	for rows.Next() {
		var entry reminderMail
		r.check(rows.Scan(&entry.to, &entry.text))
		got = append(got, entry)
	}
	r.check(rows.Err())
	if !reflect.DeepEqual(got, want) {
		r.t.Fatalf("private Teamup mail regarding %s at %s = %+v, want %+v", q.id, r.clock.Now().Format(time.RFC3339Nano), got, want)
	}
}

func (r *reminderRoom) reminder(q reminderQuestion) reminderMail {
	return reminderMail{r.agent, "Idle with a reply owed to Owner for " + q.detail +
		"\nIf you're waiting on work, run it as a background task your app tracks, so it wakes you."}
}

func (r *reminderRoom) notice(q reminderQuestion, reason string) reminderMail {
	return reminderMail{r.human, "Worker is " + reason + " and hasn't replied to " + q.detail}
}

func (r *reminderRoom) advance(d time.Duration) { r.clock.advance(r.t, d) }

func (r *reminderRoom) receipt(q reminderQuestion, member, want string) {
	r.t.Helper()
	var got string
	r.check(r.store.DB().QueryRow(`SELECT COALESCE(reply_state,'none') FROM message_receipts
		WHERE message_id=? AND member_id=?`, q.id, member).Scan(&got))
	if got != want {
		r.t.Fatalf("reply_state for %s = %q, want %q", q.id, got, want)
	}
}

func (r *reminderRoom) receiptRow(q reminderQuestion) []any {
	r.t.Helper()
	rows, err := r.store.DB().Query("SELECT * FROM message_receipts WHERE message_id=? AND member_id=?", q.id, r.agent)
	r.check(err)
	defer rows.Close()
	columns, err := rows.Columns()
	r.check(err)
	if !rows.Next() {
		r.t.Fatalf("no receipt for %s: %v", q.id, rows.Err())
	}
	values, pointers := make([]any, len(columns)), make([]any, len(columns))
	for i := range values {
		pointers[i] = &values[i]
	}
	r.check(rows.Scan(pointers...))
	return values
}

func (r *reminderRoom) config() httpapi.ConfigDocument {
	r.t.Helper()
	var doc httpapi.ConfigDocument
	r.check(json.Unmarshal(r.request(http.MethodGet, "/v1/config", r.operator.Handle, nil, http.StatusOK), &doc))
	return doc
}

func (r *reminderRoom) settings(values map[string]int, status int) []byte {
	r.t.Helper()
	return r.request(http.MethodPut, "/v1/config/settings", r.operator.Handle,
		map[string]any{"expected_revision": r.config().Revision, "values": values}, status)
}

func TestIdleReminderLifecycle(t *testing.T) {
	t.Run("A1_reminder_notice_once", func(t *testing.T) {
		r := newReminderRoom(t)
		r.report("running", "idle", nil, 0)
		r.advance(time.Minute) // Admission is later than the quiet report.
		q := r.ask("a1", r.agent, 4*time.Hour, r.operator)
		before := r.receiptRow(q)
		r.advance(15*time.Minute - time.Millisecond)
		r.mail(q)
		r.advance(time.Millisecond)
		r.mail(q, r.reminder(q))
		r.advance(5*time.Minute - time.Millisecond)
		r.mail(q, r.reminder(q))
		r.advance(time.Millisecond)
		r.mail(q, r.reminder(q), r.notice(q, "still idle"))
		r.advance(time.Hour)
		r.mail(q, r.reminder(q), r.notice(q, "still idle"))
		if got := r.receiptRow(q); !reflect.DeepEqual(got, before) {
			t.Fatalf("idle processing changed the receipt: before %v, after %v", before, got)
		}
	})
	t.Run("A2_background_work", func(t *testing.T) {
		r := newReminderRoom(t)
		q := r.ask("a2", r.agent, 4*time.Hour, r.operator)
		r.report("running", "idle", nil, 2)
		r.advance(time.Hour)
		r.mail(q)
		r.report("running", "idle", nil, 0)
		r.advance(15*time.Minute - time.Millisecond)
		r.mail(q)
		r.advance(time.Millisecond)
		r.mail(q, r.reminder(q))
	})
	for _, arm := range []struct {
		name    string
		replies bool
	}{{"busy_then_idle", false}, {"busy_then_replies", true}} {
		t.Run("A3_"+arm.name, func(t *testing.T) {
			r := newReminderRoom(t)
			q := r.ask("a3", r.agent, 4*time.Hour, r.operator)
			r.report("running", "idle", nil, 0)
			r.advance(15 * time.Minute)
			reminder := r.reminder(q)
			r.mail(q, reminder)

			r.report("running", "busy", nil, 0)
			r.advance(2 * time.Minute)
			r.mail(q, reminder)
			want := []reminderMail{reminder}
			if arm.replies {
				_, err := r.repo.SendMessage(t.Context(), chat.ActorFromSession(r.agentSession.Session), chat.SendMessageRequest{
					IdempotencyKey: "a3-answer", ChannelID: r.channel, RecipientIDs: []string{r.human},
					ContentFormat: "text/plain", ContentText: "Confirmed.", Priority: "normal", ReplyToMessageID: q.id,
				})
				r.check(err)
				r.receipt(q, r.agent, "replied")
			} else {
				r.receipt(q, r.agent, "none")
				want = append(want, r.notice(q, "still idle"))
			}
			r.report("running", "idle", nil, 0)
			r.advance(3*time.Minute - time.Millisecond)
			r.mail(q, reminder)
			r.advance(time.Millisecond)
			r.mail(q, want...)
			r.advance(time.Hour)
			r.mail(q, want...)
		})
	}
	for _, mode := range []string{"threaded", "cited"} {
		t.Run("A4_"+mode+"_reply", func(t *testing.T) {
			r := newReminderRoom(t)
			q := r.ask("a4", r.agent, 4*time.Hour, r.operator)
			r.report("running", "idle", nil, 0)
			r.advance(time.Minute)
			reply := chat.SendMessageRequest{IdempotencyKey: "answer", ChannelID: r.channel, RecipientIDs: []string{r.human},
				ContentFormat: "text/plain", ContentText: "Confirmed.", Priority: "normal"}
			if mode == "threaded" {
				reply.ReplyToMessageID = q.id
			} else {
				reply.ContentText += " " + q.id
			}
			_, err := r.repo.SendMessage(t.Context(), chat.ActorFromSession(r.agentSession.Session), reply)
			r.check(err)
			r.receipt(q, r.agent, "replied")
			r.advance(time.Hour)
			r.mail(q)
		})
	}
	t.Run("A5_deadline_first", func(t *testing.T) {
		r := newReminderRoom(t)
		r.report("running", "idle", nil, 0)
		q := r.ask("a5", r.agent, 2*time.Minute, r.operator)
		r.advance(2 * time.Minute)
		want := reminderMail{r.agent, "Reply owed to Owner for " + q.detail}
		r.mail(q, want)
		r.receipt(q, r.agent, "reminded")
		r.advance(time.Hour)
		r.mail(q, want)
		r.receipt(q, r.agent, "reminded")
	})
	for _, state := range []struct {
		name, notice string
		reason       any
	}{
		{"stopped", "stopped", nil}, {"needs_you", "needs attention: sign in again", "sign in again"}, {"limited", "", nil},
	} {
		t.Run("A6_"+state.name, func(t *testing.T) {
			r := newReminderRoom(t)
			q := r.ask("a6", r.agent, 4*time.Hour, r.operator)
			r.report(state.name, nil, state.reason, 0)
			r.advance(15*time.Minute - time.Millisecond)
			r.mail(q)
			r.advance(time.Millisecond)
			var want []reminderMail
			if state.notice != "" {
				want = append(want, r.notice(q, state.notice))
			}
			r.mail(q, want...)
			r.advance(time.Hour)
			r.mail(q, want...)
		})
	}
	t.Run("A6_person", func(t *testing.T) {
		r := newReminderRoom(t)
		q := r.ask("a6-person", r.human, 4*time.Hour, r.agentSession)
		r.advance(time.Hour)
		r.mail(q)
		r.receipt(q, r.human, "none")
	})
	t.Run("A7_live_settings_retime", func(t *testing.T) {
		r := newReminderRoom(t)
		q := r.ask("a7", r.agent, 4*time.Hour, r.operator)
		r.report("running", "idle", nil, 0)
		r.advance(2 * time.Minute)
		r.settings(map[string]int{"idle_reminder_after_ms": 180000}, http.StatusOK)
		r.advance(time.Minute - time.Millisecond)
		r.mail(q)
		r.advance(time.Millisecond)
		r.mail(q, r.reminder(q))
		r.advance(time.Minute)
		r.settings(map[string]int{"idle_notice_after_ms": 120000}, http.StatusOK)
		r.advance(time.Minute - time.Millisecond)
		r.mail(q, r.reminder(q))
		r.advance(time.Millisecond)
		r.mail(q, r.reminder(q), r.notice(q, "still idle"))
	})
	for _, count := range []struct {
		name, state string
		sub, value  any
	}{
		{"missing", "running", "idle", nil}, {"negative", "running", "idle", -1}, {"above_max", "running", "idle", 10001},
		{"fraction", "running", "idle", 1.5}, {"stopped_nonzero", "stopped", nil, 1},
	} {
		t.Run("A8_report_"+count.name, func(t *testing.T) {
			r := newReminderRoom(t)
			out := r.worker(r.reportBody(count.state, count.sub, nil, count.value), http.StatusBadRequest)
			if !strings.Contains(string(out), `"code":"invalid_request"`) {
				t.Fatalf("unexpected report refusal: %s", out)
			}
		})
	}
	t.Run("A8_report_bounds_and_change_key", func(t *testing.T) {
		r := newReminderRoom(t)
		r.worker(r.reportBody("running", "idle", nil, 10000), http.StatusNoContent)
		var before, after int64
		query := "SELECT count(*) FROM durable_events WHERE event_type='worker.state' AND affected_entity_id=?"
		r.check(r.store.DB().QueryRow(query, r.agent).Scan(&before))
		r.worker(r.reportBody("running", "idle", nil, 0), http.StatusNoContent)
		r.check(r.store.DB().QueryRow(query, r.agent).Scan(&after))
		if before < 1 || after != before+1 {
			t.Fatalf("worker.state events with count-only change: %d before, %d after", before, after)
		}
		var member struct {
			Worker map[string]json.RawMessage `json:"worker"`
		}
		r.check(json.Unmarshal(r.request(http.MethodGet, "/v1/members/"+r.agent, r.operator.Handle, nil, http.StatusOK), &member))
		if len(member.Worker) == 0 || member.Worker["background_tasks"] != nil {
			t.Fatalf("expected the ordinary worker projection without the count: %v", member.Worker)
		}
	})

	for _, setting := range []string{"idle_reminder_after_ms", "idle_notice_after_ms"} {
		for _, bound := range []int{59999, 86400001} {
			t.Run(fmt.Sprintf("A8_%s_%d", setting, bound), func(t *testing.T) {
				r := newReminderRoom(t)
				out := string(r.settings(map[string]int{setting: bound}, http.StatusUnprocessableEntity))
				if !strings.Contains(out, `"code":"config_invalid"`) || !strings.Contains(out, setting) || strings.Contains(out, "unknown") {
					t.Fatalf("expected a range refusal on the known setting %s: %s", setting, out)
				}
			})
		}
	}
	t.Run("A11_defaults_on_existing_room", func(t *testing.T) {
		r := newReminderRoom(t)
		r.stop()
		r.start()
		config := make(map[string]httpapi.ConfigEntry)
		for _, entry := range r.config().Entries {
			config[entry.Key] = entry
		}
		for key, defaultValue := range map[string]float64{"idle_reminder_after_ms": 900000, "idle_notice_after_ms": 300000, "excerpt_bytes": 300} {
			entry := config[key]
			if entry.Running != defaultValue || (key != "excerpt_bytes" && entry.Default != defaultValue) {
				t.Errorf("%s after restart: running=%v default=%v, want %v", key, entry.Running, entry.Default, defaultValue)
			}
		}
	})
	t.Run("A11_open_receipt_across_restart", func(t *testing.T) {
		r := newReminderRoom(t)
		r.report("running", "idle", nil, 0)
		q := r.ask("a11", r.agent, 4*time.Hour, r.operator)
		r.advance(20 * time.Minute)
		reminder, notice := r.reminder(q), r.notice(q, "still idle")
		r.mail(q, reminder, notice)
		r.stop()
		r.start()
		r.report("running", "idle", nil, 0)
		r.advance(2 * time.Hour)
		r.mail(q, reminder, notice, reminder, notice)
		r.receipt(q, r.agent, "none")
	})
}
