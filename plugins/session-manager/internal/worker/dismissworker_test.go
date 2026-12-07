package worker

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type dismissApp struct {
	actorApp
	id                string
	options           []string
	deletes, archives int
}

func (a *dismissApp) ID() string { return a.id }
func (a *dismissApp) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: a.options}
}
func (a *dismissApp) DeleteSession(context.Context, adapter.Subject) error  { a.deletes++; return nil }
func (a *dismissApp) ArchiveSession(context.Context, adapter.Subject) error { a.archives++; return nil }

type dismissRoom struct {
	hostRoom
	countMu    sync.Mutex
	counts     map[string]int
	dismissed  string
	reportHook func()
}

func (r *dismissRoom) PutWorkerReport(ctx context.Context, member string, body json.RawMessage) error {
	r.countMu.Lock()
	if r.counts == nil {
		r.counts = map[string]int{}
	}
	r.counts[member]++
	r.countMu.Unlock()
	if err := r.actorRoom.PutWorkerReport(ctx, member, body); err != nil {
		return err
	}
	if r.reportHook != nil {
		r.reportHook()
	}
	if member == r.dismissed {
		return &teamup.ResponseError{Status: 409, Code: "member_removed"}
	}
	return nil
}

func TestDismissWorkerA1ReportRemoval(t *testing.T) {
	for _, state := range []string{"running", "recovering"} {
		for _, retry := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/retry=%t", state, retry), func(t *testing.T) {
				ctx := context.Background()
				s, _ := openActorStore(t)
				w := sampleWorker()
				w.State = state
				w.RunSwitch = "run"
				w.LaunchNonce = stringPtr("nonce")
				if state == "running" {
					w.SubState = stringPtr("idle")
				} else {
					since := int64(1)
					w.RecoveringSinceUS = &since
				}
				if err := s.save(ctx, &w, nil); err != nil {
					t.Fatal(err)
				}
				room := &dismissRoom{dismissed: w.MemberID}
				app := &dismissApp{id: w.Adapter, options: []string{"keep"}}
				if retry {
					app.err = errors.New("stop failed")
				}
				var logs []string
				a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code", Log: func(s string) { logs = append(logs, s) }})
				if err != nil {
					t.Fatal(err)
				}
				defer a.Close()
				mustEvent(t, a, ActorEvent{Connected: true})
				if retry {
					if _, err = s.loadWorker(ctx, w.MemberID); err != nil {
						t.Fatal("failed stop lost row", err)
					}
					mustEvent(t, a, ActorEvent{Heartbeat: true})
					app.mu.Lock()
					stops := app.stops
					app.err = nil
					app.mu.Unlock()
					if stops != 1 {
						t.Fatalf("stop attempts before reconnect=%d, want 1", stops)
					}
					mustEvent(t, a, ActorEvent{Connected: true})
				}
				mustEvent(t, a, ActorEvent{Connected: true})
				if _, err = s.loadWorker(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
					t.Errorf("dismissed worker row remains: %v", err)
				}
				app.mu.Lock()
				stops := app.stops
				app.mu.Unlock()
				want := 1
				if retry {
					want = 2
				}
				if stops != want {
					t.Errorf("stop calls=%d, want %d", stops, want)
				}
				if !reflect.DeepEqual(logs, []string{"Worker member removed: the room no longer has this member."}) {
					t.Errorf("logs=%q", logs)
				}
				room.mu.Lock()
				defer room.mu.Unlock()
				if len(room.results) != 0 {
					t.Errorf("unsolicited results: %v", room.results)
				}
				outcomes, err := s.loadAllOutcomes(ctx)
				if err != nil || len(outcomes) != 0 {
					t.Errorf("unsolicited durable outcomes: %v %v", outcomes, err)
				}
			})
		}
	}
}

func TestDismissWorkerA2UnsupportedOptionKeepsConversation(t *testing.T) {
	for _, tc := range []struct {
		id, name, option string
		supported        []string
	}{
		{"claude-stream-json", "Claude Code", "delete", []string{"keep"}},
		{"opencode-service", "OpenCode", "archive", []string{"keep", "delete"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, _ := openActorStore(t)
			w := sampleWorker()
			w.Adapter = tc.id
			if err := s.save(ctx, &w, nil); err != nil {
				t.Fatal(err)
			}
			app := &dismissApp{id: tc.id, options: tc.supported}
			room := &actorRoom{}
			a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: tc.name})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			c := cmd("remove", "remove")
			c.Args = json.RawMessage(fmt.Sprintf(`{"conversation":%q}`, tc.option))
			mustEvent(t, a, ActorEvent{Command: &c})
			room.mu.Lock()
			result := room.results[c.ID]
			room.mu.Unlock()
			wantText := fmt.Sprintf("%s can't %s a conversation from Teamup; it was kept.", tc.name, tc.option)
			if result.Outcome != "done" || result.Text != wantText || string(result.Result) != `{"type":"remove","conversation":"kept"}` {
				t.Errorf("result=%+v body=%s", result, result.Result)
			}
			if _, err = s.loadWorker(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("worker remains: %v", err)
			}
			if app.deletes != 0 || app.archives != 0 {
				t.Errorf("conversation touched: delete=%d archive=%d", app.deletes, app.archives)
			}
		})
	}
}

func TestDismissWorkerA3StartupChecksEveryWorker(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	room := &dismissRoom{dismissed: "dismissed"}
	apps := map[string]*dismissApp{}
	for _, id := range []string{"dismissed", "kept"} {
		w := sampleWorker()
		w.MemberID = id
		if err := s.save(ctx, &w, nil); err != nil {
			t.Fatal(err)
		}
	}
	h, err := NewHost(ctx, s, room, func(ctx context.Context, w WorkerRecord) (*Actor, error) {
		app := &dismissApp{id: w.Adapter, options: []string{"keep"}}
		apps[w.MemberID] = app
		return newActor(ctx, s, w, app, room, ActorOptions{AppName: "Claude Code"})
	}, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
		t.Fatal("unexpected reserve")
		return WorkerRecord{}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err = h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
		t.Fatal(err)
	}
	if err = h.Startup(ctx, "server_start", "off", 0); err != nil {
		t.Fatal(err)
	}
	room.countMu.Lock()
	counts := room.counts
	room.countMu.Unlock()
	if !reflect.DeepEqual(counts, map[string]int{"dismissed": 1, "kept": 1}) {
		t.Errorf("startup reports=%v", counts)
	}
	if _, err = s.loadWorker(ctx, "dismissed"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("dismissed row remains: %v", err)
	}
	kept, err := s.loadWorker(ctx, "kept")
	if err != nil || kept.State != "stopped" {
		t.Errorf("remaining worker=%+v %v", kept, err)
	}
	apps["kept"].mu.Lock()
	stops := apps["kept"].stops
	apps["kept"].mu.Unlock()
	if stops != 0 {
		t.Errorf("remaining worker stopped %d times", stops)
	}
}

func TestDismissWorkerCleanupSurvivesHostRestart(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.State = "running"
	w.RunSwitch = "run"
	w.SubState = stringPtr("idle")
	w.LaunchNonce = stringPtr("nonce")
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	room := &dismissRoom{dismissed: w.MemberID}
	app := &dismissApp{id: w.Adapter, options: []string{"keep"}}
	app.err = errors.New("stop failed")
	var logs []string
	options := ActorOptions{AppName: "Claude Code", Log: func(s string) { logs = append(logs, s) }}
	a, err := NewActor(ctx, s, w.MemberID, app, room, options)
	if err != nil {
		t.Fatal(err)
	}
	mustEvent(t, a, ActorEvent{Connected: true})
	a.Close()
	nextApp := &dismissApp{id: w.Adapter, options: []string{"keep"}}
	a, err = NewActor(ctx, s, w.MemberID, nextApp, room, options)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "on"}})
	mustEvent(t, a, ActorEvent{Heartbeat: true})
	nextApp.mu.Lock()
	stops := nextApp.stops
	nextApp.mu.Unlock()
	if stops != 0 {
		t.Errorf("retried before connect: %d", stops)
	}
	mustEvent(t, a, ActorEvent{Connected: true})
	mustEvent(t, a, ActorEvent{Startup: &Startup{Purpose: "server_start", RestartPolicy: "on"}})
	if _, err = s.loadWorker(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("row survived restart cleanup: %v", err)
	}
	if !reflect.DeepEqual(logs, []string{"Worker member removed: the room no longer has this member."}) {
		t.Errorf("logs=%q", logs)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.results) != 0 {
		t.Errorf("unsolicited results: %v", room.results)
	}
}

// A pending stop can fail during restart resolution. It must not prevent the
// first membership check, or a dismissed worker could remain stuck forever.
func TestDismissWorkerStartupReportsBeforeFailedResume(t *testing.T) {
	ctx := context.Background()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.State = "running"
	w.RunSwitch = "run"
	w.SubState = stringPtr("idle")
	op := operationRecord{MemberID: w.MemberID, CommandID: "cmd_interrupted_stop", Kind: "stop", Args: []byte(`{}`), Snapshot: []byte(`{}`), Phase: "forward", Commit: roomCommit{State: "committed"}, Steps: []journalStep{{Step: "stop_app", Status: "pending"}}}
	if err := s.save(ctx, &w, &op); err != nil {
		t.Fatal(err)
	}
	room := &dismissRoom{dismissed: w.MemberID}
	app := &dismissApp{id: w.Adapter, options: []string{"keep"}}
	app.err = errors.New("stop failed")
	a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	_, _ = a.Handle(ctx, ActorEvent{Connected: true})
	room.countMu.Lock()
	reports := room.counts[w.MemberID]
	room.countMu.Unlock()
	if reports != 1 {
		t.Fatalf("membership reports=%d, want 1 even if resume fails", reports)
	}
	app.mu.Lock()
	app.err = nil
	app.mu.Unlock()
	mustEvent(t, a, ActorEvent{Connected: true})
	if _, err = s.loadWorker(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("worker survived interrupted operation: %v", err)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.results) != 0 {
		t.Errorf("unsolicited results: %v", room.results)
	}
}

func TestDismissWorkerA1FetchedRemoveOwnsCleanup(t *testing.T) {
	for _, tc := range []struct {
		id, name, option, conversation string
		supported                      []string
		nativeDeletes                  int
		text                           string
	}{
		{"codex-app-server", "Codex", "delete", "deleted", []string{"keep", "archive", "delete"}, 1, ""},
		{"claude-stream-json", "Claude Code", "delete", "kept", []string{"keep"}, 0, "Claude Code can't delete a conversation from Teamup; it was kept."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s, _ := openActorStore(t)
			w := sampleWorker()
			w.Adapter = tc.id
			w.State = "running"
			w.RunSwitch = "run"
			w.SubState = stringPtr("idle")
			if err := s.save(ctx, &w, nil); err != nil {
				t.Fatal(err)
			}
			room := &dismissRoom{dismissed: w.MemberID}
			c := cmd("cmd_pending_remove", "remove")
			c.Args = json.RawMessage(fmt.Sprintf(`{"conversation":%q}`, tc.option))
			room.commands = []teamup.HostCommand{c}
			app := &dismissApp{id: tc.id, options: tc.supported}
			var logs []string
			h, err := NewHost(ctx, s, room, func(ctx context.Context, w WorkerRecord) (*Actor, error) {
				return newActor(ctx, s, w, app, room, ActorOptions{AppName: tc.name, Log: func(s string) { logs = append(logs, s) }})
			}, func(context.Context, teamup.HostCommand) (WorkerRecord, error) {
				t.Fatal("unexpected reserve")
				return WorkerRecord{}, nil
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			if err = h.Connect(ctx, teamup.HostCapabilityReport{}); err != nil {
				t.Fatal(err)
			}
			room.mu.Lock()
			result := room.results[c.ID]
			room.mu.Unlock()
			want := fmt.Sprintf(`{"type":"remove","conversation":%q}`, tc.conversation)
			if result.Outcome != "done" || string(result.Result) != want || result.Text != tc.text {
				t.Errorf("explicit removal result=%+v body=%s", result, result.Result)
			}
			if app.deletes != tc.nativeDeletes {
				t.Errorf("native DeleteSession calls=%d, want %d", app.deletes, tc.nativeDeletes)
			}
			if len(logs) != 0 {
				t.Errorf("dismiss acted despite known remove: %q", logs)
			}
			if _, err = s.loadWorker(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("worker row remains: %v", err)
			}
		})
	}
}

// The host can fetch the remove while this actor is still waiting for a
// report's response. Its queued mailbox notice already counts as host knowledge.
func TestDismissWorkerA1FetchedRemoveDuringReport(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, _ := openActorStore(t)
	w := sampleWorker()
	w.Adapter = "codex-app-server"
	w.State = "running"
	w.RunSwitch = "run"
	w.SubState = stringPtr("idle")
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var blockOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	room := &dismissRoom{dismissed: w.MemberID, reportHook: func() {
		blockOnce.Do(func() {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}}
	app := &dismissApp{id: w.Adapter, options: []string{"keep", "delete"}}
	var logs []string
	a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Codex", Log: func(s string) { logs = append(logs, s) }})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	defer unblock()
	first, err := a.post(ctx, ActorEvent{Context: &teamup.WorkerContext{}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	c := cmd("cmd_pending_during_report", "remove")
	c.Args = []byte(`{"conversation":"delete"}`)
	fetched, err := a.post(ctx, ActorEvent{PendingList: &PendingList{RemoveKnown: true, IDs: map[string]bool{c.ID: true}}})
	if err != nil {
		t.Fatal(err)
	}
	command, err := a.post(ctx, ActorEvent{Command: &c})
	if err != nil {
		t.Fatal(err)
	}
	unblock()
	for _, receipt := range []<-chan actorReply{first, fetched, command} {
		select {
		case r := <-receipt:
			if r.err != nil {
				t.Fatal(r.err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	room.mu.Lock()
	result := room.results[c.ID]
	room.mu.Unlock()
	if result.Outcome != "done" || string(result.Result) != `{"type":"remove","conversation":"deleted"}` || app.deletes != 1 {
		t.Errorf("result=%+v delete calls=%d", result, app.deletes)
	}
	if len(logs) != 0 {
		t.Errorf("dismiss preempted a known remove: %q", logs)
	}
}

func TestDismissWorkerRemovedActorRejectsNewCommands(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s, _ := openActorStore(t)
	w := sampleWorker()
	if err := s.save(ctx, &w, nil); err != nil {
		t.Fatal(err)
	}
	room := &dismissRoom{dismissed: w.MemberID}
	app := &dismissApp{id: w.Adapter, options: []string{"keep"}}
	a, err := NewActor(ctx, s, w.MemberID, app, room, ActorOptions{AppName: "Claude Code"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err = a.Handle(ctx, ActorEvent{Connected: true}); err != nil {
		t.Fatal(err)
	}
	c := cmd("cmd_start_after_removal", "start")
	if _, err = a.Handle(ctx, ActorEvent{Command: &c}); err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	result := room.results[c.ID]
	room.mu.Unlock()
	if result.Outcome != "refused" || result.Text != "The worker was removed." {
		t.Errorf("result=%+v", result)
	}
	if _, err = s.loadWorker(ctx, w.MemberID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("removed worker recreated: %v", err)
	}
}
