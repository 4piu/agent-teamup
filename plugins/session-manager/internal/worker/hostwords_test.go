package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type wordsLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *wordsLog) add(s string) { l.mu.Lock(); l.lines = append(l.lines, s); l.mu.Unlock() }
func (l *wordsLog) all() string  { l.mu.Lock(); defer l.mu.Unlock(); return strings.Join(l.lines, "\n") }

func wordsActor(t *testing.T, w WorkerRecord) (*Actor, *actorApp, *actorRoom, *wordsLog) {
	t.Helper()
	s, _ := openActorStore(t)
	if err := s.save(context.Background(), &w, nil); err != nil {
		t.Fatal(err)
	}
	app, room, log := &actorApp{}, &actorRoom{}, &wordsLog{}
	a, err := NewActor(context.Background(), s, w.MemberID, app, room, ActorOptions{Now: func() time.Time { return time.Unix(10, 0) }, Wait: func(context.Context, time.Duration) error { return nil }, AppName: "Claude Code", Log: log.add, StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a, app, room, log
}

func runningWorker() WorkerRecord {
	w := sampleWorker()
	w.RunSwitch, w.State = "run", "running"
	idle := "idle"
	w.SubState = &idle
	return w
}

func resultOf(room *actorRoom, id string) teamup.WorkerCommandResult {
	room.mu.Lock()
	defer room.mu.Unlock()
	return room.results[id]
}

// A-1 and A-2 (H-1): an unexpected error is replaced by the kind's sentence
// and goes to the log; text written for people passes unchanged.
func TestHostWordsUnexpectedEffectErrorIsReplacedAndLogged(t *testing.T) {
	for _, row := range []struct {
		name, kind string
		err        error
		text       string
		logged     bool
	}{
		{"plain", "compact", errors.New("boom: x"), "Couldn't compact the conversation because of an unexpected error. The details are in the host's log.", true},
		{"wrapped plain", "compact", fmt.Errorf("native: %w", errors.New("boom: x")), "Couldn't compact the conversation because of an unexpected error. The details are in the host's log.", true},
		{"user action", "compact", fmt.Errorf("wrapped: %w", &adapter.UserActionError{Text: "Close the other window.", Err: errors.New("boom: x")}), "Close the other window.", false},
		{"unsupported", "compact", adapter.ErrUnsupported, "Claude Code can't compact a conversation from Teamup.", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			a, app, room, log := wordsActor(t, runningWorker())
			app.err = row.err
			c := cmd("c1", row.kind)
			mustEvent(t, a, ActorEvent{Command: &c})
			r := resultOf(room, "c1")
			if r.Outcome != "failed" || r.Text != row.text {
				t.Fatalf("result = %+v", r)
			}
			want := "command c1 " + row.kind + " for member: " + row.err.Error()
			if got := strings.Contains(log.all(), want); got != row.logged {
				t.Fatalf("log has raw line = %v, want %v:\n%s", got, row.logged, log.all())
			}
		})
	}
}

// A-1: a failed remove carries the sentence in its reason as well.
func TestHostWordsFailedRemoveReasonIsPlain(t *testing.T) {
	a, app, room, log := wordsActor(t, runningWorker())
	app.err = errors.New("boom: x")
	c := cmd("rm", "remove")
	c.Args = []byte(`{"conversation":"delete"}`)
	mustEvent(t, a, ActorEvent{Command: &c})
	r := resultOf(room, "rm")
	want := "Couldn't remove the agent because of an unexpected error. The details are in the host's log."
	if r.Outcome != "failed" || r.Text != want || !strings.Contains(string(r.Result), want) || strings.Contains(string(r.Result), "boom") {
		t.Fatalf("result = %+v %s", r, r.Result)
	}
	if !strings.Contains(log.all(), "command rm remove for member: boom: x") {
		t.Fatal(log.all())
	}
}

// A-3 (H-2).
func TestHostWordsSetupReason(t *testing.T) {
	got, err := needsYouText(setupRequired, "Claude Code", "")
	if err != nil || got != "Claude Code needs setup on this machine. The details are in the host's log. Then press Start." {
		t.Fatal(got, err)
	}
	got, err = needsYouText(setupRequired, "Claude Code", "install the CLI")
	if err != nil || got != "Claude Code needs setup on this machine: install the CLI. Then press Start." {
		t.Fatal(got, err)
	}
}

func TestHostWordsLostAppSetupReasonKeepsOnlyUserActionText(t *testing.T) {
	for _, row := range []struct {
		name string
		err  error
		want string
		log  bool
	}{
		{"plain", errors.New("exec: boom"), "Claude Code needs setup on this machine. The details are in the host's log. Then press Start.", true},
		{"user action", &adapter.UserActionError{Text: "install the CLI", Err: errors.New("exec: boom")}, "Claude Code needs setup on this machine: install the CLI. Then press Start.", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			a, app, _, log := wordsActor(t, runningWorker())
			app.class = adapter.SetupRequired
			v := mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Exited, Err: row.err}))
			if got := value(v.Worker.Reason); got != row.want {
				t.Fatalf("reason = %q", got)
			}
			if strings.Contains(log.all(), "exec: boom") != row.log {
				t.Fatalf("log = %q", log.all())
			}
		})
	}
}

// A-4 (H-3, H-5): a restart during a create is worded once.
func TestHostWordsRestartDuringCreateReadsOnce(t *testing.T) {
	r, err := resolvePendingEffect(context.Background(), pendingInput("create_conversation"), &pendingApp{})
	if err != nil || r.FailureText != "The host restarted during this command." {
		t.Fatalf("%+v %v", r, err)
	}
	text := r.FailureText
	op := operationRecord{MemberID: "member", CommandID: "cr", Kind: "create", Args: []byte(`{}`), Phase: "undo", FailureText: &text, Snapshot: []byte(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1,
		Steps: []journalStep{{Step: "reserve", Status: "done"}, {Step: "create_conversation", Status: "not_undone", Reason: "unknown_effect", Detail: stringPtr("one may have been left")}}}
	s, _ := openActorStore(t)
	w := sampleWorker()
	if err := s.save(context.Background(), &w, &op); err != nil {
		t.Fatal(err)
	}
	room := &actorRoom{}
	a, err := NewActor(context.Background(), s, w.MemberID, &actorApp{}, room, ActorOptions{AppName: "Claude Code", Wait: func(context.Context, time.Duration) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	mustEvent(t, a, ActorEvent{Connected: true})
	want := "The host restarted during this command. Couldn't undo: removing the new conversation (the host restarted during this step)."
	if got := resultOf(room, "cr").Text; got != want {
		t.Fatalf("text = %q", got)
	}
}

// H-5: an undo sentence the opening text already holds isn't repeated.
func TestHostWordsFinishUndoSaysEachSentenceOnce(t *testing.T) {
	text := "Couldn't undo: removing the new conversation (the host restarted during this step)."
	op := operationRecord{MemberID: "member", CommandID: "cr", Kind: "create", Args: []byte(`{}`), Phase: "undo", FailureText: &text, Snapshot: []byte(`{}`), Commit: roomCommit{State: "none"}, StartedAtUS: 1,
		Steps: []journalStep{{Step: "create_conversation", Status: "not_undone", Reason: "unknown_effect", Detail: stringPtr("d")}}}
	s, _ := openActorStore(t)
	w := sampleWorker()
	if err := s.save(context.Background(), &w, &op); err != nil {
		t.Fatal(err)
	}
	room := &actorRoom{}
	a, err := NewActor(context.Background(), s, w.MemberID, &actorApp{}, room, ActorOptions{AppName: "Claude Code", Wait: func(context.Context, time.Duration) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	mustEvent(t, a, ActorEvent{Connected: true})
	if got := resultOf(room, "cr").Text; got != text {
		t.Fatalf("text = %q", got)
	}
}

// A-8 (host side of H-7): the room's refusal is the failure text, by its message.
func TestHostWordsRoomRefusalIsShownByItsMessage(t *testing.T) {
	for _, row := range []struct {
		name string
		err  error
		text string
		line string
	}{
		{"conflict", &teamup.ResponseError{Status: 409, Code: "subject_conflict", Message: "Another agent is already on this conversation."}, "Another agent is already on this conversation.", "Room refused rebind: HTTP 409 subject_conflict: Another agent is already on this conversation."},
		{"no message", &teamup.ResponseError{Status: 404, Code: "gone"}, "The room couldn't apply this change.", "Room refused rebind: HTTP 404 gone: "},
	} {
		t.Run(row.name, func(t *testing.T) {
			text, ok := roomRefusalText(nil, "rebind", row.err)
			if !ok || text != row.text {
				t.Fatalf("text = %q %v", text, ok)
			}
			log := &wordsLog{}
			roomRefusalText(log.add, "rebind", fmt.Errorf("put: %w", row.err))
			if log.all() != row.line {
				t.Fatalf("log = %q", log.all())
			}
		})
	}
	for _, err := range []error{errors.New("boom"), &teamup.ResponseError{Status: 500, Code: "internal", Message: "database is locked"}} {
		if _, ok := roomRefusalText(nil, "rebind", err); ok {
			t.Fatalf("%v was taken for a refusal", err)
		}
	}
}

func TestHostWordsRebindRefusalFailsCommandWithRoomMessage(t *testing.T) {
	a, _, room, log := wordsActor(t, sampleWorker())
	room.reportErr = &teamup.ResponseError{Status: 409, Code: "subject_conflict", Message: "Another agent is already on this conversation."}
	c := cmd("cr", "create")
	mustEvent(t, a, ActorEvent{Command: &c})
	r := resultOf(room, "cr")
	if r.Outcome != "failed" || r.Text != "Another agent is already on this conversation." {
		t.Fatalf("result = %+v", r)
	}
	if !strings.Contains(log.all(), "Room refused rebind: HTTP 409 subject_conflict: Another agent is already on this conversation.") {
		t.Fatal(log.all())
	}
}

// roomOverHTTP is the host's real room client talking to a test server; the
// command results still go to the recording room.
type roomOverHTTP struct {
	*actorRoom
	client *teamup.Client
}

func (r roomOverHTTP) PutWorkerReport(ctx context.Context, member string, body json.RawMessage) error {
	return r.client.PutWorkerReport(ctx, member, body)
}

// A-8 (H-7, host half): the room's exact answers to a rebind, through the real
// client, become the command's failure text; a 500 stays pending (R-26).
func TestHostWordsRoomAnswersThroughTheRealClient(t *testing.T) {
	const movedBody = `{"error":{"code":"subject_conflict","message":"This agent moved to another conversation while the command ran.","details":{}}}`
	const occupiedBody = `{"error":{"code":"subject_conflict","message":"Another agent is already on this conversation.","details":{}}}`
	for _, row := range []struct {
		name    string
		status  int
		body    string
		text    string
		line    string
		pending bool
	}{
		{"moved", 409, movedBody, "This agent moved to another conversation while the command ran.", "Room refused rebind: HTTP 409 subject_conflict: This agent moved to another conversation while the command ran.", false},
		{"occupied", 409, occupiedBody, "Another agent is already on this conversation.", "Room refused rebind: HTTP 409 subject_conflict: Another agent is already on this conversation.", false},
		{"no message", 404, `{}`, "The room couldn't apply this change.", "Room refused rebind: HTTP 404 : ", false},
		{"server error", 500, `{"error":{"code":"internal","message":"database is locked","details":{}}}`, "", "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(row.status)
				_, _ = w.Write([]byte(row.body))
			}))
			defer server.Close()
			address := server.Listener.Addr().String()
			httpClient := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, address)
			}}}
			s, _ := openActorStore(t)
			w := sampleWorker()
			if err := s.save(context.Background(), &w, nil); err != nil {
				t.Fatal(err)
			}
			recording, log := &actorRoom{}, &wordsLog{}
			room := roomOverHTTP{recording, teamup.NewClientWithHTTP(teamup.Bootstrap{SessionHandle: "handle"}, httpClient)}
			a, err := NewActor(context.Background(), s, w.MemberID, &actorApp{}, room, ActorOptions{Now: func() time.Time { return time.Unix(10, 0) }, Wait: func(context.Context, time.Duration) error { return nil }, AppName: "Claude Code", Log: log.add, StartApp: func(context.Context, WorkerRecord) (string, error) { return "nonce", nil }})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			c := cmd("cr", "create")
			if row.pending {
				_, _ = a.Handle(context.Background(), ActorEvent{Command: &c}) // the 500 is returned to the caller to retry
			} else {
				mustEvent(t, a, ActorEvent{Command: &c})
			}
			r := resultOf(recording, "cr")
			if row.pending {
				op, err := s.loadOperation(context.Background(), w.MemberID)
				if err != nil || r.Outcome != "" || op.Phase != "forward" || len(op.Steps) == 0 {
					t.Fatalf("a 500 must stay pending: result=%+v op=%+v %v", r, op, err)
				}
				if last := op.Steps[len(op.Steps)-1]; last.Step != "rebind" || last.Status != "pending" || last.Request == nil {
					t.Fatalf("rebind step = %+v", last)
				}
				return
			}
			if r.Outcome != "failed" || r.Text != row.text || !strings.Contains(log.all(), row.line) {
				t.Fatalf("result = %+v\nlog = %s", r, log.all())
			}
		})
	}
}

// AT-346 U-3: a refused model is a needs-you reason with the app's own message.
func TestHostWordsModelRefusedReason(t *testing.T) {
	long := strings.Repeat("é", 600)
	for _, row := range []struct{ name, message, want string }{
		{"as given", "Insufficient balance.", "OpenCode refused the model opencode/glm-5.3: Insufficient balance. Change the model, then press Start."},
		{"trimmed, full stop added", "  Not paid for  ", "OpenCode refused the model opencode/glm-5.3: Not paid for. Change the model, then press Start."},
		{"question and bang end", "Really?", "OpenCode refused the model opencode/glm-5.3: Really? Change the model, then press Start."},
		{"cut at 500", long, "OpenCode refused the model opencode/glm-5.3: " + strings.Repeat("é", 499) + "…. Change the model, then press Start."},
	} {
		if got := modelRefusedText("OpenCode", "opencode/glm-5.3", row.message); got != row.want {
			t.Fatalf("%s: %q", row.name, got)
		}
	}
}

func TestHostWordsRefusedModelErrorIsNeedsYou(t *testing.T) {
	a, app, _, _ := wordsActor(t, runningWorker())
	app.class = adapter.ModelRefused
	model := "opencode/glm-5.3"
	a.worker.Model = &model
	v := mustEvent(t, a, appEvent(adapter.Event{Kind: adapter.Error, Err: &adapter.ModelRefusedError{Message: "Insufficient balance."}}))
	want := "Claude Code refused the model opencode/glm-5.3: Insufficient balance. Change the model, then press Start."
	if v.Worker.State != "needs_you" || value(v.Worker.Reason) != want {
		t.Fatalf("%s %q", v.Worker.State, value(v.Worker.Reason))
	}
}
