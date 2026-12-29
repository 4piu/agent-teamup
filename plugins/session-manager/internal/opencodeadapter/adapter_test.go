package opencodeadapter

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

const sid = "ses_0123456789abcdefghijklmnop"

func (*fakeNative) ProcessIdentity() nativeprocess.Identity {
	return nativeprocess.Identity{PID: 42, StartTicks: 123}
}

type fakeNative struct {
	done                                        chan struct{}
	once                                        sync.Once
	events                                      chan opencode.ExecutionEvent
	watchError                                  chan error
	ready, active, interrupted                  bool
	promptErr, errorGet, errorClose             error
	session                                     opencode.Session
	credentialActive                            bool
	credentialErr                               error
	models                                      []opencode.ModelOption
	pages                                       []opencode.SessionListPage
	scanned, prompts, deletes, closes, switches int
	mcpCalls                                    int
	created                                     opencode.CreateOptions
	watching                                    chan struct{}
	usage                                       opencode.Usage
	usageErr                                    error
	usageReads                                  chan struct{}
	// What single reads of the catalog answer, in order; the last
	// answer repeats. readCalls counts them.
	reads     [][]opencode.ModelOption
	readCalls int
	readErr   error

	commands   int
	commandErr error
}

func newFake() *fakeNative {
	return &fakeNative{usageReads: make(chan struct{}, 100), done: make(chan struct{}), events: make(chan opencode.ExecutionEvent, 8), watchError: make(chan error, 1), watching: make(chan struct{}), ready: true, session: opencode.Session{ID: sid, Model: &opencode.ModelRef{ProviderID: "provider", ID: "model"}}, models: []opencode.ModelOption{{Model: "provider/model", Variants: []string{"low"}}}}
}
func (f *fakeNative) CreateSession(_ context.Context, o opencode.CreateOptions) (opencode.Session, error) {
	f.created = o
	return f.session, nil
}
func (f *fakeNative) GetSession(context.Context, string) (opencode.Session, error) {
	return f.session, f.errorGet
}
func (f *fakeNative) ListModels(context.Context) ([]opencode.ModelOption, error) {
	return f.models, nil
}
func (f *fakeNative) ReadModels(context.Context) ([]opencode.ModelOption, error) {
	f.readCalls++
	if f.readErr != nil {
		return nil, f.readErr
	}
	if len(f.reads) == 0 {
		return f.models, nil
	}
	i := min(f.readCalls-1, len(f.reads)-1)
	return f.reads[i], nil
}
func (f *fakeNative) HasActiveCredential(context.Context) (bool, error) {
	return f.credentialActive, f.credentialErr
}
func (f *fakeNative) ListSessions(_ context.Context, cursor *string) (opencode.SessionListPage, error) {
	if f.scanned >= len(f.pages) {
		return opencode.SessionListPage{}, nil
	}
	p := f.pages[f.scanned]
	f.scanned++
	return p, nil
}
func (f *fakeNative) SessionActive(context.Context, string) (bool, error) {
	select {
	case <-f.watching:
	default:
		return false, errors.New("active before watch ready")
	}
	return f.active, nil
}
func (f *fakeNative) SwitchModel(_ context.Context, _ string, m opencode.ModelRef) (opencode.Session, error) {
	f.switches++
	f.session.Model = &m
	return f.session, nil
}
func (f *fakeNative) PromptMessage(context.Context, string, string) (string, error) {
	f.prompts++
	return "msg_fake", f.promptErr
}
func (f *fakeNative) Compact(context.Context, string) error           { return nil }
func (f *fakeNative) Interrupt(context.Context, string) (bool, error) { return f.interrupted, nil }
func (f *fakeNative) MCPStatus(context.Context) (map[string]string, error) {
	f.mcpCalls++
	return map[string]string{"teamup": "connected"}, nil
}
func (f *fakeNative) DeleteSession(context.Context, string) error { f.deletes++; return nil }
func (f *fakeNative) WatchExecutions(ctx context.Context, ready func(), handle func(opencode.ExecutionEvent)) error {
	if f.ready {
		close(f.watching)
		ready()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-f.watchError:
			return err
		case e := <-f.events:
			handle(e)
		}
	}
}
func (f *fakeNative) ReadUsage(context.Context) (opencode.Usage, error) {
	f.usageReads <- struct{}{}
	return f.usage, f.usageErr
}
func (f *fakeNative) Close(context.Context) error {
	f.closes++
	f.once.Do(func() { close(f.done) })
	return f.errorClose
}
func (f *fakeNative) Done() <-chan struct{} { return f.done }
func fakeAdapter(t *testing.T, f *fakeNative) *Adapter {
	return &Adapter{Executable: "/fake/opencode", Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, opencode.LaunchOptions) (Native, error) { return f, nil }}
}
func launch() adapter.Launch {
	return adapter.Launch{Subject: adapter.Subject{Namespace: "opencode", Value: sid}, Folder: "/project/work", Model: "provider/model", Env: []string{"TEAMUP_MANAGED_LINK=/socket", "TEAMUP_MANAGED_MEMBER=member", "TEAMUP_MANAGED_NONCE=nonce", "TEAMUP_MANAGED_SUBJECT=opencode:" + sid, "UNRELATED=hidden"}}
}
func event(t *testing.T, events <-chan adapter.Event, kind adapter.EventKind) {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case e := <-events:
			if e.Kind == adapter.Limits && kind != adapter.Limits {
				continue
			}
			if e.Kind != kind {
				t.Fatalf("event=%+v, want %v", e, kind)
			}
			return
		case <-timer.C:
			t.Fatal("missing event")
		}
	}
}
func TestLandAndEventLifecycle(t *testing.T) {
	f := newFake()
	a := fakeAdapter(t, f)
	ctx := context.Background()
	if err := a.Land(ctx, "r", "text"); err == nil || err.Error() != "OpenCode is not running." {
		t.Fatal(err)
	}
	es, err := a.Start(ctx, launch())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(ctx, launch().Subject)
	event(t, es, adapter.Idle)
	f.promptErr = errors.New("refused")
	if err := a.Land(ctx, "r", "text"); err != f.promptErr {
		t.Fatal(err)
	}
	f.promptErr = nil
	if err := a.Land(ctx, "r", "text"); err != nil {
		t.Fatal(err)
	}
	if err := a.Land(ctx, "r2", "text"); err == nil || err.Error() != "OpenCode is busy." || f.prompts != 2 {
		t.Fatal(err, f.prompts)
	}
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventSucceeded, SessionID: "other"}
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventEnqueued, SessionID: sid}
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventSucceeded, SessionID: sid}
	event(t, es, adapter.Idle)
	for _, kind := range []string{opencode.EventFailed, opencode.EventInterrupted} {
		f.events <- opencode.ExecutionEvent{Kind: opencode.EventStarted, SessionID: sid}
		event(t, es, adapter.Busy)
		f.events <- opencode.ExecutionEvent{Kind: kind, SessionID: sid, ErrorType: "unknown", Error: "unknown: it broke"}
		_, e := next(t, es, adapter.Idle, adapter.Error)
		// Only a failed execution is marked, with the app's text.
		if e.Kind != adapter.Idle || e.Failed != (kind == opencode.EventFailed) || e.Failed && (e.Err == nil || e.Err.Error() != "unknown: it broke") {
			t.Fatalf("%s: %+v", kind, e)
		}
	}
	same, err := a.Attach(ctx, launch())
	if err != nil || same != es {
		t.Fatal(err)
	}
	f.watchError <- errors.New("stream broke")
	event(t, es, adapter.Error)
}
func TestStartReadinessAndClassification(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fakeNative)
		want  adapter.Class
	}{{"missing", func(f *fakeNative) { f.errorGet = opencode.ErrSessionNotFound }, adapter.ConversationUnavailable}, {"sign-in", func(f *fakeNative) { f.models = nil }, adapter.AuthRequired}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			tc.setup(f)
			a := fakeAdapter(t, f)
			_, err := a.Start(context.Background(), launch())
			if err == nil || a.Classify(err) != tc.want || f.closes != 1 {
				t.Fatal(err, f.closes)
			}
		})
	}
	t.Run("stream timeout", func(t *testing.T) {
		old := eventOpenTimeout
		eventOpenTimeout = 20 * time.Millisecond
		defer func() { eventOpenTimeout = old }()
		f := newFake()
		f.ready = false
		a := fakeAdapter(t, f)
		start := time.Now()
		_, err := a.Start(context.Background(), launch())
		if err != errEventOpen || time.Since(start) > time.Second || f.closes != 1 {
			t.Fatal(err, f.closes)
		}
	})
	t.Run("stream ended before ready", func(t *testing.T) {
		f := newFake()
		f.ready = false
		f.watchError <- errors.New("EOF")
		a := fakeAdapter(t, f)
		_, err := a.Start(context.Background(), launch())
		if !errors.Is(err, errEventOpen) || f.closes != 1 {
			t.Fatal(err)
		}
	})
	t.Run("busy and model", func(t *testing.T) {
		f := newFake()
		f.active = true
		f.session.Model = nil
		a := fakeAdapter(t, f)
		var appProcess localruntime.ProcessIdentity
		l := launch()
		l.ReportProcess = func(identity localruntime.ProcessIdentity) { appProcess = identity }
		es, err := a.Start(context.Background(), l)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Stop(context.Background(), launch().Subject)
		if appProcess != (localruntime.ProcessIdentity{PID: 42, Started: 123}) {
			t.Fatalf("owned process = %+v", appProcess)
		}
		event(t, es, adapter.Busy)
		if f.switches != 1 {
			t.Fatal(f.switches)
		}
		if err := a.AbortTurn(context.Background(), launch().Subject); err == nil || err.Error() != "The worker has no task running." {
			t.Fatal(err)
		}
		f.interrupted = true
		if err := a.AbortTurn(context.Background(), launch().Subject); err != nil {
			t.Fatal(err)
		}
		f.once.Do(func() { close(f.done) })
		event(t, es, adapter.Exited)
	})
}
func TestExactLaunchConfigAndTemporaryEnvironment(t *testing.T) {
	a := fakeAdapter(t, newFake())
	program, err := adapter.ManagedConnectorProgram(a.Project)
	if err != nil {
		t.Fatal(err)
	}
	got := a.launchConfig(launch(), program)
	want := fmt.Sprintf(`{"mcp":{"teamup":{"type":"local","command":[%q,"connector","opencode","mcp","--managed","--project",%q],"cwd":%q,"environment":{"TEAMUP_MANAGED_LINK":"/socket","TEAMUP_MANAGED_MEMBER":"member","TEAMUP_MANAGED_NONCE":"nonce","TEAMUP_MANAGED_SUBJECT":"opencode:%s"},"disabled":false}},"permission":{"*":"allow"}}`, program, a.Project, a.Project, sid)
	if got != want {
		t.Fatalf("config=%s", got)
	}
	t.Setenv("OPENCODE_CONFIG_CONTENT", "inherited")
	t.Setenv("OPENCODE_DISABLE_PROJECT_CONFIG", "0")
	a.Launch = func(_ context.Context, o opencode.LaunchOptions) (Native, error) {
		joined := strings.Join(o.Environment, "\n")
		if !strings.Contains(joined, "OPENCODE_DISABLE_PROJECT_CONFIG=1") || strings.Contains(joined, "OPENCODE_CONFIG_CONTENT=") {
			t.Fatalf("temporary config inherited")
		}
		return newFake(), nil
	}
	if _, err := a.Capabilities(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func TestCreateRollbackAndCapabilitiesCandidates(t *testing.T) {
	for _, fail := range []bool{false, true} {
		f := newFake()
		if fail {
			f.errorClose = errors.New("close failed")
		}
		a := fakeAdapter(t, f)
		s, err := a.Create(context.Background(), "/folder", nil, "provider/nested/model", nil)
		if fail {
			if err == nil || f.deletes != 1 {
				t.Fatal(err, f.deletes)
			}
		} else if err != nil || s.Value != sid || f.deletes != 0 {
			t.Fatal(s, err)
		}
		if f.created.Title != "" || f.created.Agent != "" || f.created.Model.ID != "nested/model" || f.prompts != 0 {
			t.Fatal(f.created)
		}
	}
	f := newFake()
	a := fakeAdapter(t, f)
	next := "next"
	rows := []opencode.SessionSummary{}
	for i := 0; i < 51; i++ {
		rows = append(rows, opencode.SessionSummary{ID: sid, Directory: a.Project})
	}
	f.pages = []opencode.SessionListPage{{Sessions: rows, NextCursor: &next}, {Sessions: rows, NextCursor: &next}, {Sessions: rows, NextCursor: &next}, {Sessions: rows, NextCursor: &next}, {Sessions: rows}}
	c, err := a.Capabilities(context.Background())
	if err != nil || len(c.Candidates) != 200 || f.scanned != 4 || c.Autocompact != nil || !reflect.DeepEqual(c.RemoveOptions, []string{"keep", "delete"}) || !reflect.DeepEqual(c.Models, []adapter.ModelChoice{{Model: "provider/model", Efforts: []string{"low"}}}) {
		t.Fatalf("caps=%+v scanned=%d err=%v", c, f.scanned, err)
	}
	if a.Classify(errors.New("other")) != adapter.Recoverable {
		t.Fatal("classification")
	}
}

func TestStartDoesNotWaitForMCPHandshake(t *testing.T) {
	f := newFake()
	a := fakeAdapter(t, f)
	_, err := a.Start(context.Background(), launch())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), launch().Subject)
	if f.mcpCalls != 0 {
		t.Fatalf("Start called MCP status %d times while its actor cannot answer hello", f.mcpCalls)
	}
}

// Only positive absence of stored sign-in requires user action.
func TestOCOFFLINEStartClassification(t *testing.T) {
	for _, tc := range []struct {
		name          string
		catalog       bool
		active        bool
		credentialErr error
		wantError     bool
		want          adapter.Class
	}{
		{name: "provider available", catalog: true},
		{name: "provider absent active credential", active: true, wantError: true, want: adapter.Recoverable},
		{name: "provider absent no active credential", wantError: true, want: adapter.AuthRequired},
		{name: "credential endpoint HTTP 500", credentialErr: errors.New("OpenCode API returned HTTP 500"), wantError: true, want: adapter.Recoverable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			if !tc.catalog {
				f.models = nil
			}
			f.credentialActive = tc.active
			f.credentialErr = tc.credentialErr
			a := fakeAdapter(t, f)
			_, err := a.Start(context.Background(), launch())
			if err == nil {
				defer a.Stop(context.Background(), launch().Subject)
			}
			if (err != nil) != tc.wantError {
				t.Fatalf("error=%v, want error=%v", err, tc.wantError)
			}
			if err != nil && a.Classify(err) != tc.want {
				t.Fatalf("error=%v class=%v, want %v", err, a.Classify(err), tc.want)
			}
		})
	}
}

type slowDispositionClose struct {
	*fakeNative
	closeDeadline time.Time
}

func (n *slowDispositionClose) DeleteSession(context.Context, string) error { return nil }

func (n *slowDispositionClose) Close(ctx context.Context) error {
	n.closeDeadline, _ = ctx.Deadline()
	// Reaping may outlast the context even when Close requests termination on time.
	time.Sleep(2 * time.Second)
	return n.fakeNative.Close(ctx)
}

func TestTemporaryDispositionReturnsByDeadlineWhileReaping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		native := &slowDispositionClose{fakeNative: newFake()}
		app := fakeAdapter(t, native.fakeNative)
		app.Launch = func(context.Context, opencode.LaunchOptions) (Native, error) { return native, nil }
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		deadline, _ := ctx.Deadline()
		if err := app.DeleteSession(ctx, adapter.Subject{Namespace: "opencode", Value: sid}); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Error("disposition waited past its deadline for the temporary server to reap")
		}
		<-native.Done()
		if !native.closeDeadline.Equal(deadline) {
			t.Errorf("temporary server close deadline = %v, want %v", native.closeDeadline, deadline)
		}
	})
}

func (*fakeNative) Commands(context.Context) ([]opencode.AppCommand, error) {
	return []opencode.AppCommand{{Name: "explain"}}, nil
}

func (f *fakeNative) SendCommand(context.Context, string, string, string) error {
	f.commands++
	return f.commandErr
}

func TestConversationCommandReservesOpenCodeUntilCompletion(t *testing.T) {
	f := newFake()
	a := fakeAdapter(t, f)
	ctx := t.Context()
	subject := launch().Subject
	events, err := a.Start(ctx, launch())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(ctx, subject)
	event(t, events, adapter.Idle)

	f.commandErr = errors.New("The command could not be queued.")
	var refusal *adapter.UserActionError
	if _, err := a.Send(ctx, subject, "/explain first"); !errors.As(err, &refusal) || refusal.Text != f.commandErr.Error() {
		t.Fatalf("native refusal = %v", err)
	}
	f.commandErr = nil
	if got, err := a.Send(ctx, subject, "/explain first"); err != nil || got.Outcome != "sent" {
		t.Fatalf("first command = %+v, %v", got, err)
	}
	// The command endpoint has answered, and the start frame is still held.
	for _, text := range []string{"/explain second", "typed text"} {
		if _, err := a.Send(ctx, subject, text); !errors.As(err, &refusal) || refusal.Text != "OpenCode is busy." {
			t.Errorf("send %q before start frame = %v, want busy", text, err)
		}
	}
	if err := a.Land(ctx, "another-landing", "landed text"); err == nil || err.Error() != "OpenCode is busy." {
		t.Errorf("landing before start frame = %v, want busy", err)
	}
	if f.commands != 2 || f.prompts != 0 {
		t.Errorf("native writes before completion: %d commands, %d prompts", f.commands, f.prompts)
	}
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventStarted, SessionID: sid}
	event(t, events, adapter.Busy)
	f.events <- opencode.ExecutionEvent{Kind: opencode.EventSucceeded, SessionID: sid}
	event(t, events, adapter.Idle)
	if got, err := a.Send(ctx, subject, "/explain next"); err != nil || got.Outcome != "sent" {
		t.Fatalf("send after completion = %+v, %v", got, err)
	}
}
