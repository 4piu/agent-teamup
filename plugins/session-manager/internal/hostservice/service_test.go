package hostservice

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claudeadapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/managedlink"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/worker"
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
func (*serviceApp) Create(context.Context, string, map[string]json.RawMessage, string, adapter.Effort) (adapter.Subject, error) {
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
	mu          sync.Mutex
	service     teamup.ServiceContext
	configReads chan int64
	commands    []teamup.HostCommand
	order       []string
	reports     chan teamup.WorkerReport
	results     chan teamup.WorkerCommandResult
	watch       chan func(teamup.Event)
	fetches     chan int
	blockFetch  chan struct{}
	fetchCount  int
}

func (r *serviceRoom) ServiceContext(context.Context) (teamup.ServiceContext, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.configReads != nil {
		r.configReads <- r.service.Config.Sequence
	}
	return r.service, nil
}
func (r *serviceRoom) setCandidateRefresh(ms string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.service.Config = &teamup.PluginConfig{Sections: map[string]json.RawMessage{
		"templates": r.service.Config.Sections["templates"],
		"plugin":    json.RawMessage(`{"candidate_refresh_ms":` + ms + `}`),
	}}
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
	project, err := os.MkdirTemp("", "manager-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(project) })
	active := filepath.Join(project, ".teamup", "data", "plugins", "teamup.session-manager")
	if err = os.MkdirAll(active, 0700); err != nil {
		t.Fatal(err)
	}
	b := teamup.Bootstrap{SocketPath: testRoomEndpoint(t, project), DataPath: active, ProjectID: "room", ServiceID: "host", HeartbeatIntervalMS: 100}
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
	args, _ := json.Marshal(map[string]any{"host": "host", "template": "template", "folder": project, "model": "requested", "effort": nil, "autocompact": "auto"})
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
	wantPath, err := managedlink.SocketPath(project, b.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(nonce) != 64 || path != wantPath {
		t.Fatal("launch authority missing")
	}
	c, err := dialTestLink(t, path)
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
	checkTestLinkClosed(t, path)
	checkTestHostStore(t, filepath.Join(project, ".teamup", "data", "host", "host.sqlite3"))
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
	room.commands = []teamup.HostCommand{{ID: "create", MemberID: "member", Kind: "create", Args: json.RawMessage(`{"host":"host","template":"template","folder":"/missing-manager-fixture","model":"vanished","effort":null,"autocompact":"auto"}`)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	result := receive(t, room.results)
	if result.Outcome != "refused" || result.Text != "Claude Code doesn't offer the model vanished. Choose one of the models it lists." {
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

type capturedLog struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (l *capturedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data.Write(p)
}
func (l *capturedLog) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.data.String() }
func captureLog(t *testing.T) *capturedLog {
	t.Helper()
	l := &capturedLog{}
	old := log.Writer()
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(old) })
	return l
}

type refreshRoom struct {
	*serviceRoom
	refreshMu  sync.Mutex
	contextErr error
	invalid    bool
	caps       chan teamup.HostCapabilityReport
}

func (r *refreshRoom) ServiceContext(ctx context.Context) (teamup.ServiceContext, error) {
	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()
	if r.contextErr != nil {
		return teamup.ServiceContext{}, r.contextErr
	}
	if r.invalid {
		return teamup.ServiceContext{Config: &teamup.PluginConfig{Sections: map[string]json.RawMessage{"templates": json.RawMessage(`false`)}}}, nil
	}
	return r.serviceRoom.ServiceContext(ctx)
}
func (r *refreshRoom) PutHostReport(ctx context.Context, c teamup.HostCapabilityReport) error {
	if err := r.serviceRoom.PutHostReport(ctx, c); err != nil {
		return err
	}
	r.caps <- c
	return nil
}

type probeApp struct {
	*serviceApp
	probeMu  sync.Mutex
	probeErr error
	model    string
	calls    chan error
}

func (a *probeApp) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	a.probeMu.Lock()
	e, m := a.probeErr, a.model
	a.probeMu.Unlock()
	if a.calls != nil {
		a.calls <- e
	}
	if e != nil {
		return adapter.Capabilities{}, e
	}
	if m == "" {
		return a.serviceApp.Capabilities(ctx)
	}
	return adapter.Capabilities{Models: []adapter.ModelChoice{{Model: m}}, RemoveOptions: []string{"keep"}}, nil
}
func startRefreshService(t *testing.T, initial error) (*refreshRoom, *probeApp, chan error, context.CancelFunc, *capturedLog) {
	t.Helper()
	b, base, app := serviceFixture(t)
	r := &refreshRoom{serviceRoom: base, caps: make(chan teamup.HostCapabilityReport, 32)}
	p := &probeApp{serviceApp: app, probeErr: initial, model: "initial", calls: make(chan error, 32)}
	logs := captureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { defer close(done); done <- run(ctx, b, r, func() adapter.Adapter { return p }) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("service did not stop")
		}
	})
	return r, p, done, cancel, logs
}
func nextCaps(t *testing.T, r *refreshRoom, done <-chan error) teamup.HostCapabilityReport {
	t.Helper()
	select {
	case c := <-r.caps:
		return c
	case e := <-done:
		t.Fatalf("host exited during capability refresh: %v", e)
	case <-time.After(3 * time.Second):
		t.Fatal("capability report never recovered")
	}
	return teamup.HostCapabilityReport{}
}
func TestCapabilityFailureAtStartupIsNonfatalAndRetriesAfterTheRefreshInterval(t *testing.T) {
	fastClock(t, time.Minute)
	r, p, done, _, logs := startRefreshService(t, context.DeadlineExceeded)
	first := nextCaps(t, r, done)
	if len(first.Adapters) != 1 || len(first.Adapters[0].Models) != 0 {
		t.Fatal("failed adapter advertised without previous success", first)
	}
	_ = receive(t, r.watch)
	p.probeMu.Lock()
	p.probeErr = nil
	p.probeMu.Unlock()
	recovered := nextCaps(t, r, done)
	if len(recovered.Adapters) != 1 || recovered.Adapters[0].Models[0].Model != "initial" {
		t.Fatal(recovered)
	}
	if !strings.Contains(logs.String(), "Couldn't read Claude Code's models: context deadline exceeded") {
		t.Fatal(logs.String())
	}
}
func TestConfigurationWakeFailuresKeepHostAndRetry(t *testing.T) {
	for _, failure := range []string{"probe", "context", "apply"} {
		t.Run(failure, func(t *testing.T) {
			fastClock(t, time.Minute)
			r, p, done, _, logs := startRefreshService(t, nil)
			_ = nextCaps(t, r, done)
			watch := receive(t, r.watch)
			_ = receive(t, p.calls)
			r.refreshMu.Lock()
			p.probeMu.Lock()
			switch failure {
			case "probe":
				p.probeErr = errors.New("probe unavailable")
			case "context":
				r.contextErr = errors.New("context unavailable")
			case "apply":
				r.invalid = true
			}
			p.probeMu.Unlock()
			r.refreshMu.Unlock()
			r.setCandidateRefresh("60000")
			watch(teamup.Event{EventType: "config.changed", Sequence: 1})
			// Observe the injected refresh failure before restoring the dependency.
			deadline := time.NewTimer(3 * time.Second)
			defer deadline.Stop()
			for !strings.Contains(logs.String(), map[string]string{"probe": "Couldn't read Claude Code's models:", "context": "context unavailable", "apply": "Host configuration"}[failure]) {
				select {
				case e := <-done:
					t.Fatalf("host exited: %v", e)
				case <-deadline.C:
					t.Fatal("refresh failure was not logged", logs.String())
				case <-time.After(time.Millisecond):
				}
			}
			// A failed probe publishes an unavailable entry, without stale models.
			if failure == "probe" {
				select {
				case c := <-r.caps:
					if len(c.Adapters) != 1 || len(c.Adapters[0].Models) != 0 {
						t.Fatal("stale model report", c)
					}
				default:
				}
			}
			r.refreshMu.Lock()
			r.contextErr = nil
			r.invalid = false
			r.refreshMu.Unlock()
			p.probeMu.Lock()
			p.probeErr = nil
			p.model = "recovered"
			p.probeMu.Unlock()
			c := nextCaps(t, r, done)
			if len(c.Adapters) != 1 || c.Adapters[0].Models[0].Model != "recovered" {
				t.Fatal(c)
			}
		})
	}
}

func TestServiceHelloRefusesStaleAndUnknownWithExactFrameAndClose(t *testing.T) {
	b, room, app := serviceFixture(t)
	logs := captureLog(t)
	project := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(b.DataPath))))
	args, _ := json.Marshal(map[string]any{"host": "host", "template": "template", "folder": project, "model": "requested", "effort": nil, "autocompact": "auto"})
	room.commands = []teamup.HostCommand{{ID: "create", MemberID: "member", Kind: "create", Args: args}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	t.Cleanup(func() {
		cancel()
		if e := receive(t, done); e != nil {
			t.Error(e)
		}
	})
	launch := receive(t, app.launches)
	var socket string
	for _, env := range launch.Env {
		if v, ok := strings.CutPrefix(env, "TEAMUP_MANAGED_LINK="); ok {
			socket = v
		}
	}
	for _, tc := range []struct{ member, reason string }{{"member", "stale_launch"}, {"absent", "unknown_member"}} {
		c, err := dialTestLink(t, socket)
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(time.Second))
		if err = json.NewEncoder(c).Encode(map[string]any{"type": "hello", "protocol": 1, "member_id": tc.member, "launch_nonce": strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(c)
		line, err := reader.ReadString('\n')
		if err != nil || line != `{"type":"refused","reason":"`+tc.reason+`"}`+"\n" {
			t.Fatal(line, err)
		}
		if _, err = reader.ReadByte(); !errors.Is(err, io.EOF) {
			t.Fatal("refused socket did not close", err)
		}
		c.Close()
	}
	if !strings.Contains(logs.String(), "Managed link refused: stale launch.") {
		t.Fatal(logs.String())
	}
}

func TestHelloOperationalFailureDoesNotClaimUnknownMember(t *testing.T) {
	logs := captureLog(t)
	result := helloResponse(context.Background(), func(context.Context, string, worker.ActorEvent) (worker.ActorView, error) {
		return worker.ActorView{}, context.Canceled
	}, managedlink.Frame{Type: "hello", MemberID: "member"})
	if result.Type != "" {
		t.Fatal("operational error generated protocol refusal", result)
	}
	if !strings.Contains(logs.String(), "Managed link closed: context canceled.") {
		t.Fatal(logs.String())
	}
}

func TestHelloOperationalFailureClosesSocketWithoutFrame(t *testing.T) {
	logs := captureLog(t)
	dir, err := os.MkdirTemp("", "mgr-err-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket, err := managedlink.SocketPath(dir, testRoomEndpoint(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	server, err := managedlink.Listen(context.Background(), socket, func(ctx context.Context, f managedlink.Frame) managedlink.Frame {
		return helloResponse(ctx, func(context.Context, string, worker.ActorEvent) (worker.ActorView, error) {
			return worker.ActorView{}, errors.New("worker actor is closed")
		}, f)
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	c, err := dialTestLink(t, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	if err = json.NewEncoder(c).Encode(managedlink.Frame{Type: "hello", Protocol: 1, MemberID: "member", LaunchNonce: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	raw, err := bufio.NewReader(c).ReadString('\n')
	if raw != "" || !errors.Is(err, io.EOF) {
		t.Fatal("operational error wrote a protocol frame or kept socket", raw, err)
	}
	if !strings.Contains(logs.String(), "Managed link closed: worker actor is closed.") {
		t.Fatal(logs.String())
	}
}

func TestCapabilityRefreshFailureKeepsRunningWorkerAlive(t *testing.T) {
	fastClock(t, time.Minute)
	b, base, app := serviceFixture(t)
	logs := captureLog(t)
	room := &refreshRoom{serviceRoom: base, caps: make(chan teamup.HostCapabilityReport, 32)}
	p := &probeApp{serviceApp: app, calls: make(chan error, 32)}
	project := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(b.DataPath))))
	args, _ := json.Marshal(map[string]any{"host": "host", "template": "template", "folder": project, "model": "requested", "effort": nil, "autocompact": "auto"})
	base.commands = []teamup.HostCommand{{ID: "create", MemberID: "member", Kind: "create", Args: args}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { defer close(done); done <- run(ctx, b, room, func() adapter.Adapter { return p }) }()
	t.Cleanup(func() {
		cancel()
		if err := receive(t, done); err != nil {
			t.Error(err)
		}
	})
	launch := receive(t, app.launches)
	_ = nextCaps(t, room, done)
	var nonce, socket string
	for _, env := range launch.Env {
		if v, ok := strings.CutPrefix(env, "TEAMUP_MANAGED_NONCE="); ok {
			nonce = v
		}
		if v, ok := strings.CutPrefix(env, "TEAMUP_MANAGED_LINK="); ok {
			socket = v
		}
	}
	c, err := dialTestLink(t, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	json.NewEncoder(c).Encode(managedlink.Frame{Type: "hello", Protocol: 1, MemberID: "member", LaunchNonce: nonce})
	if _, err = bufio.NewReader(c).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	json.NewEncoder(c).Encode(managedlink.Frame{Type: "joined"})
	if result := receive(t, room.results); result.Outcome != "done" {
		t.Fatal(result)
	}
	watch := receive(t, room.watch)
	// Drain the startup catalog probe and the fresh create admission read.
	_ = receive(t, p.calls)
	_ = receive(t, p.calls)
	p.probeMu.Lock()
	p.probeErr = errors.New("probe unavailable")
	p.probeMu.Unlock()
	base.setCandidateRefresh("60000")
	watch(teamup.Event{EventType: "config.changed", Sequence: 1})
	if err = receive(t, p.calls); err == nil {
		t.Fatal("fault not applied")
	}
	// The failed read is retried after a refresh interval while the same worker stays alive.
	if err = receive(t, p.calls); err == nil {
		t.Fatal("failed read was not retried")
	}
	app.mu.Lock()
	stops := app.stops
	app.mu.Unlock()
	if stops != 0 {
		t.Fatal("refresh stopped the running app", stops)
	}
	if !strings.Contains(logs.String(), "Couldn't read Claude Code's models:") {
		t.Fatal(logs.String())
	}
	p.probeMu.Lock()
	p.probeErr = nil
	p.probeMu.Unlock()
	_ = nextCaps(t, room, done)
}

func TestUnopenableAdoptFailsWithConversationText(t *testing.T) {
	b, room, app := serviceFixture(t)
	room.commands = []teamup.HostCommand{{ID: "adopt", MemberID: "member", Kind: "add_existing", Args: json.RawMessage(`{"host":"host","template":"template","conversation":"unopenable","autocompact":"auto"}`)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	result := receive(t, room.results)
	if result.Outcome != "refused" || result.Text != "That conversation can't be opened in Claude Code." {
		t.Errorf("result=%+v", result)
	}
	select {
	case launch := <-app.launches:
		t.Errorf("unopenable Adopt launched: %+v", launch)
	default:
	}
	_ = receive(t, room.watch)
	cancel()
	if err := receive(t, done); err != nil {
		t.Fatal(err)
	}
}

func (*serviceApp) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: []string{"keep"}}
}
func (*serviceApp) Candidates(context.Context) ([]adapter.Candidate, error) {
	return []adapter.Candidate{}, nil
}

func TestStreamOpeningWithUnchangedConfigurationReadsOnlyCandidates(t *testing.T) {
	frozenClock(t)
	b, room, _ := serviceFixture(t)
	room.configReads = make(chan int64, 8)
	app := &overlapApp{entered: make(chan string, 8), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	t.Cleanup(func() {
		cancel()
		if err := receive(t, done); err != nil {
			t.Error(err)
		}
	})
	watch := receive(t, room.watch)
	if got := receive(t, room.configReads); got != 0 {
		t.Fatalf("startup read configuration at sequence %d, want 0", got)
	}
	room.mu.Lock()
	startup := room.service.Config
	room.service.Config = &teamup.PluginConfig{
		Sequence: 9,
		Revision: "unrelated-room-change",
		Sections: map[string]json.RawMessage{"templates": append(json.RawMessage(nil), startup.Sections["templates"]...)},
	}
	room.mu.Unlock()

	watch(teamup.Event{EventType: teamup.StreamOpenedEvent})
	if got := receive(t, room.configReads); got != 9 {
		t.Fatalf("opening read configuration at sequence %d, want 9", got)
	}
	if got := receive(t, app.entered); got != "candidates" {
		t.Fatalf("opening started a %s read, want candidates", got)
	}
	close(app.release)
	select {
	case got := <-app.entered:
		t.Fatalf("opening started a second read (%s) with unchanged configuration", got)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestStreamOpeningCountsAsAWakeOfEachKind(t *testing.T) {
	b, room, app := serviceFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, b, room, func() adapter.Adapter { return app }) }()
	watch := receive(t, room.watch)
	if n := receive(t, room.fetches); n != 1 {
		t.Fatal(n)
	}
	// Admitted after the connect fetch and before the stream's opening frame: no event ever names it.
	room.mu.Lock()
	room.commands = []teamup.HostCommand{{ID: "create", MemberID: "member", Kind: "create", Args: json.RawMessage(`{"host":"host","template":"template","folder":"/missing-manager-fixture","model":"vanished","effort":null,"autocompact":"auto"}`)}}
	room.mu.Unlock()
	watch(teamup.Event{EventType: teamup.StreamOpenedEvent})
	if result := receive(t, room.results); result.Outcome != "refused" {
		t.Fatal(result)
	}
	// The same command also arriving as an event is not run twice.
	watch(teamup.Event{Sequence: 5, EventType: "worker.command"})
	select {
	case r := <-room.results:
		t.Fatal("the command ran twice", r)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	if err := receive(t, done); err != nil {
		t.Fatal(err)
	}
}

func (*serviceApp) History(context.Context, adapter.Subject, string, adapter.HistoryQuery) (adapter.HistoryPage, error) {
	return adapter.HistoryPage{}, adapter.ErrUnsupported
}

func (*serviceApp) Commands(context.Context, adapter.Subject) ([]adapter.AppCommand, error) {
	return nil, nil
}
func (*serviceApp) Send(context.Context, adapter.Subject, string) (adapter.SendResult, error) {
	return adapter.Sent(), nil
}
