package hostservice

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudeadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/google/uuid"
)

type serviceApp struct {
	mu       sync.Mutex
	launches chan adapter.Launch
	events   chan adapter.Event
	stops    int
}

func (*serviceApp) ID() string { return "claude-stream-json" }
func (*serviceApp) Capabilities(context.Context) (adapter.Capabilities, error) {
	return adapter.Capabilities{Models: []adapter.ModelChoice{{Model: "requested"}}, RemoveOptions: []string{"keep"}}, nil
}
func (*serviceApp) Create(context.Context, string, map[string]json.RawMessage) (adapter.Subject, error) {
	return adapter.Subject{Namespace: claudeadapter.Namespace, Value: uuid.NewString()}, nil
}
func (*serviceApp) Adopt(context.Context, string) (adapter.Subject, string, error) {
	return adapter.Subject{}, "", errors.New("unused")
}
func (a *serviceApp) Start(_ context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	a.launches <- l
	return a.events, nil
}
func (a *serviceApp) Attach(context.Context, adapter.Launch) (<-chan adapter.Event, error) {
	return a.events, nil
}
func (a *serviceApp) Stop(context.Context, adapter.Subject) error {
	a.mu.Lock()
	a.stops++
	a.mu.Unlock()
	return nil
}
func (*serviceApp) DeleteSession(context.Context, adapter.Subject) error {
	return adapter.ErrUnsupported
}
func (*serviceApp) ArchiveSession(context.Context, adapter.Subject) error {
	return adapter.ErrUnsupported
}
func (*serviceApp) AbortTurn(context.Context, adapter.Subject) error                 { return adapter.ErrUnsupported }
func (*serviceApp) Compact(context.Context, adapter.Subject) error                   { return adapter.ErrUnsupported }
func (*serviceApp) SetModel(context.Context, adapter.Subject, string, *string) error { return nil }
func (*serviceApp) ReadModel(context.Context, adapter.Subject) (string, *string, error) {
	return "native-model", nil, nil
}
func (*serviceApp) Classify(error) adapter.Class               { return adapter.Recoverable }
func (*serviceApp) Land(context.Context, string, string) error { return nil }

type serviceRoom struct {
	mu         sync.Mutex
	service    teamup.ServiceContext
	commands   []teamup.HostCommand
	order      []string
	reports    chan teamup.WorkerReport
	results    chan teamup.WorkerCommandResult
	watch      chan func(teamup.Event)
	fetches    chan int
	blockFetch chan struct{}
	fetchCount int
}

func (r *serviceRoom) ServiceContext(context.Context) (teamup.ServiceContext, error) {
	return r.service, nil
}
func (r *serviceRoom) Publish(context.Context, bool, []teamup.PublishedOperation) error { return nil }
func (r *serviceRoom) WatchEvents(ctx context.Context, _ int64, handle func(teamup.Event), _ func(int64)) (int64, error) {
	r.watch <- handle
	<-ctx.Done()
	return 0, ctx.Err()
}
func (r *serviceRoom) PutHostReport(context.Context, teamup.HostCapabilityReport) error {
	r.mu.Lock()
	r.order = append(r.order, "capabilities")
	r.mu.Unlock()
	return nil
}
func (r *serviceRoom) PutWorkerReport(_ context.Context, _ string, body json.RawMessage) error {
	var report teamup.WorkerReport
	if err := json.Unmarshal(body, &report); err != nil {
		return err
	}
	r.mu.Lock()
	r.order = append(r.order, "worker")
	r.mu.Unlock()
	r.reports <- report
	return nil
}
func (r *serviceRoom) PostCommandResult(_ context.Context, _ string, result teamup.WorkerCommandResult) error {
	r.mu.Lock()
	r.commands = nil
	r.mu.Unlock()
	r.results <- result
	return nil
}
func (r *serviceRoom) ListPendingHostCommands(ctx context.Context) ([]teamup.HostCommand, error) {
	r.mu.Lock()
	r.fetchCount++
	n := r.fetchCount
	commands := append([]teamup.HostCommand{}, r.commands...)
	r.mu.Unlock()
	r.fetches <- n
	if n == 2 && r.blockFetch != nil {
		select {
		case <-r.blockFetch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return commands, nil
}
func serviceFixture(t *testing.T) (teamup.Bootstrap, *serviceRoom, *serviceApp) {
	t.Helper()
	project, err := os.MkdirTemp("/tmp", "p6-host-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(project) })
	active := filepath.Join(project, ".teamup", "data", "plugins", "teamup.session-manager")
	if err = os.MkdirAll(active, 0700); err != nil {
		t.Fatal(err)
	}
	b := teamup.Bootstrap{DataPath: active, ProjectID: "room", ServiceID: "host", HeartbeatIntervalMS: 100}
	room := &serviceRoom{service: teamup.ServiceContext{ServiceID: "host", LaunchPurpose: "requested", Config: &teamup.PluginConfig{Sections: map[string]json.RawMessage{"templates": json.RawMessage(`{"template":{"adapter":"claude-stream-json"}}`)}}}, reports: make(chan teamup.WorkerReport, 64), results: make(chan teamup.WorkerCommandResult, 64), watch: make(chan func(teamup.Event), 1), fetches: make(chan int, 16)}
	app := &serviceApp{launches: make(chan adapter.Launch, 8), events: make(chan adapter.Event, 8)}
	return b, room, app
}
func receive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("unit event did not arrive")
		var zero T
		return zero
	}
}

func TestExecutableServiceUsesHostStoreNativePairAndCurrentNonce(t *testing.T) {
	b, room, app := serviceFixture(t)
	project := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(b.DataPath))))
	args, _ := json.Marshal(map[string]any{"host": "host", "template": "template", "folder": project, "model": "requested", "effort": nil})
	room.commands = []teamup.HostCommand{{ID: "create", MemberID: "member", Kind: "create", Args: args}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	l := receive(t, app.launches)
	if l.Model != "requested" {
		t.Fatal(l)
	}
	var nonce, path string
	for _, env := range l.Env {
		if v, ok := strings.CutPrefix(env, "TEAMUP_MANAGED_NONCE="); ok {
			nonce = v
		}
		if v, ok := strings.CutPrefix(env, "TEAMUP_MANAGED_LINK="); ok {
			path = v
		}
	}
	if len(nonce) != 64 || path != filepath.Join(project, ".teamup", "runtime", "host-link.sock") {
		t.Fatal("launch authority missing")
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	enc := json.NewEncoder(c)
	reader := bufio.NewReader(c)
	enc.Encode(map[string]any{"type": "hello", "protocol": 1, "member_id": "member", "launch_nonce": nonce})
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, `"welcome"`) {
		t.Fatal(line, err)
	}
	enc.Encode(map[string]any{"type": "joined"})
	result := receive(t, room.results)
	if result.Outcome != "done" {
		t.Fatal(result)
	}
	for {
		report := receive(t, room.reports)
		if report.State == "running" {
			if report.Model == nil || *report.Model != "native-model" {
				t.Fatal("requested pair used as native confirmation", report)
			}
			break
		}
	}
	c.Close()
	app.events <- adapter.Event{Kind: adapter.Busy}
	for {
		report := receive(t, room.reports)
		if report.SubState != nil && *report.SubState == "busy" {
			break
		}
	}
	room.mu.Lock()
	if len(room.order) == 0 || room.order[0] != "capabilities" {
		t.Fatal(room.order)
	}
	room.mu.Unlock()
	cancel()
	if err = receive(t, done); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("managed socket retained", err)
	}
	info, err := os.Stat(filepath.Join(project, ".teamup", "data", "host", "host.sqlite3"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.stops != 1 {
		t.Fatal("native closure missing", app.stops)
	}
}

func TestWorkerCommandEventsCoalesceDuringPendingFetch(t *testing.T) {
	b, room, app := serviceFixture(t)
	room.blockFetch = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	watch := receive(t, room.watch)
	if n := receive(t, room.fetches); n != 1 {
		t.Fatal(n)
	}
	watch(teamup.Event{Sequence: 1, EventType: "worker.command"})
	if n := receive(t, room.fetches); n != 2 {
		t.Fatal(n)
	}
	for i := int64(2); i < 102; i++ {
		watch(teamup.Event{Sequence: i, EventType: "worker.command"})
	}
	close(room.blockFetch)
	if n := receive(t, room.fetches); n != 3 {
		t.Fatal(n)
	}
	select {
	case n := <-room.fetches:
		t.Fatal("event burst caused redundant fetches", n)
	case <-time.After(30 * time.Millisecond):
	}
	cancel()
	if err := receive(t, done); err != nil {
		t.Fatal(err)
	}
}

func TestCreateModelDisappearedFailsBeforeReserveOrLaunch(t *testing.T) {
	b, room, app := serviceFixture(t)
	// Both the folder and model are invalid: the frozen model check runs first.
	room.commands = []teamup.HostCommand{{ID: "create", MemberID: "member", Kind: "create", Args: json.RawMessage(`{"host":"host","template":"template","folder":"/missing-p6-unit-folder","model":"vanished","effort":null}`)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	result := receive(t, room.results)
	if result.Outcome != "failed" || result.Text != "Claude Code doesn't offer the model vanished. Choose one of the models it lists." {
		t.Fatal(result)
	}
	select {
	case l := <-app.launches:
		t.Fatal("launched unlisted model", l)
	default:
	}
	_ = receive(t, room.watch) // Startup has completed before shutdown.
	cancel()
	if err := receive(t, done); err != nil {
		t.Fatal(err)
	}
}
