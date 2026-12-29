package codexadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

const threadID = "123e4567-e89b-12d3-a456-426614174000"
const turnID = "223e4567-e89b-12d3-a456-426614174000"

func (*fakeNative) ProcessIdentity() nativeprocess.Identity {
	return nativeprocess.Identity{PID: 42, StartTicks: 123}
}

type fakeNative struct {
	Native                              // Unexpected native calls panic rather than silently succeed.
	done                                chan struct{}
	calls                               []string
	start                               codex.StartOptions
	resume                              codex.ResumeOptions
	startErr, turnErr, waitErr, readErr error
	firstStartErr                       error
	startConfigs                        []map[string]any
	waitTurn                            *codex.Turn // the terminal turn Create waits for; completed when nil
	resumeErr                           error
	thread                              codex.Thread
	requestID, prompt                   string
	models                              []codex.ModelOption
	modelReads                          int
	pages                               []codex.ThreadListPage
}

func fake() *fakeNative {
	return &fakeNative{done: make(chan struct{}), thread: codex.Thread{ID: threadID, Status: codex.ThreadStatus{Type: "idle"}}}
}
func (n *fakeNative) Start(_ context.Context, o codex.StartOptions) (codex.ControllerObservation, error) {
	n.calls = append(n.calls, "start")
	n.start = o
	n.startConfigs = append(n.startConfigs, o.Config)
	if len(n.startConfigs) == 1 && n.firstStartErr != nil {
		return codex.ControllerObservation{}, n.firstStartErr
	}
	return codex.ControllerObservation{Thread: codex.Thread{ID: threadID}}, n.startErr
}
func (n *fakeNative) Resume(_ context.Context, o codex.ResumeOptions) (codex.ControllerObservation, error) {
	n.resume = o
	return codex.ControllerObservation{}, n.resumeErr
}
func (n *fakeNative) StartTurn(_ context.Context, id, request, prompt string) (codex.Turn, error) {
	n.calls = append(n.calls, "turn")
	n.requestID, n.prompt = request, prompt
	return codex.Turn{ID: turnID}, n.turnErr
}
func (n *fakeNative) WaitTurnTerminal(ctx context.Context, id, turn string) (codex.Turn, error) {
	n.calls = append(n.calls, "wait")
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 120*time.Second {
		return codex.Turn{}, errors.New("missing onboarding bound")
	}
	if n.waitTurn != nil {
		return *n.waitTurn, n.waitErr
	}
	return codex.Turn{ID: turnID, Status: "completed"}, n.waitErr
}
func (n *fakeNative) DeleteThread(_ context.Context, id string) error {
	n.calls = append(n.calls, "delete")
	return nil
}
func (n *fakeNative) Close(context.Context) error {
	select {
	case <-n.done:
	default:
		close(n.done)
		n.calls = append(n.calls, "close")
	}
	return nil
}
func (n *fakeNative) Done() <-chan struct{} { return n.done }
func (n *fakeNative) Read(context.Context, string, bool) (codex.Thread, error) {
	return n.thread, n.readErr
}
func (n *fakeNative) NotificationCursor() uint64 { return 0 }
func (n *fakeNative) WaitNotificationAfter(ctx context.Context, _ uint64) (codex.Notification, error) {
	<-ctx.Done()
	return codex.Notification{}, ctx.Err()
}
func (*fakeNative) SignedOut(context.Context) (bool, error) { return false, nil }
func (n *fakeNative) ListModels(context.Context) ([]codex.ModelOption, error) {
	n.modelReads++
	return n.models, nil
}
func (n *fakeNative) ListThreads(_ context.Context, _ string, _ *string) (codex.ThreadListPage, error) {
	p := n.pages[0]
	n.pages = n.pages[1:]
	return p, nil
}
func ptr(s string) *string { return &s }
func testAdapter(t *testing.T, n *fakeNative) *Adapter {
	return &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
}

func TestLandRules(t *testing.T) {
	a := &Adapter{}
	if err := a.Land(context.Background(), "request", "mail"); err == nil || err.Error() != "Codex is not running." {
		t.Fatal(err)
	}
	n := fake()
	a.native = n
	a.subject = adapter.Subject{Namespace: "codex", Value: threadID}
	a.activeTurn = turnID
	if err := a.Land(context.Background(), "request", "mail"); err == nil || err.Error() != "Codex is busy." || len(n.calls) != 0 {
		t.Fatal(err, n.calls)
	}
	a.activeTurn = ""
	if err := a.Land(context.Background(), "request", "exact mail"); err != nil || n.requestID != "request" || n.prompt != "exact mail" {
		t.Fatal(err, n)
	}
	if err := a.Land(context.Background(), "second", "lost mail"); err == nil || err.Error() != "Codex is busy." || len(n.calls) != 1 {
		t.Fatal(err, n.calls)
	}
	a.activeTurn = ""
	n.turnErr = &codex.ControllerError{Message: "native refusal"}
	if err := a.Land(context.Background(), "third", "mail"); err == nil || err.Error() != "native refusal" {
		t.Fatal(err)
	}
}
func TestCreatePersistsOnboardingAndRollsBackFailures(t *testing.T) {
	for _, step := range []string{"success", "missing teamup transport", "start", "turn", "wait", "timeout"} {
		t.Run(step, func(t *testing.T) {
			n := fake()
			a := testAdapter(t, n)
			failure := &codex.ControllerError{Message: "native refusal"}
			switch step {
			case "missing teamup transport":
				n.firstStartErr = &codex.ControllerError{Kind: codex.ErrorMissingTeamupTransport, DefiniteNoEffect: true}
			case "start":
				n.startErr = failure
			case "turn":
				n.turnErr = failure
			case "wait":
				n.waitErr = failure
			case "timeout":
				n.waitErr = context.DeadlineExceeded
			}
			var launch codex.LaunchOptions
			a.Launch = func(_ context.Context, o codex.LaunchOptions) (Native, error) { launch = o; return n, nil }
			subject, err := a.Create(context.Background(), "/folder", map[string]json.RawMessage{"sandbox": json.RawMessage(`"read-only"`), "base_instructions": json.RawMessage(`"instructions"`)}, "model", ptr("low"))
			want := []string{"start", "turn", "wait", "close"}
			switch step {
			case "missing teamup transport":
				want = []string{"start", "start", "turn", "wait", "close"}
			case "start":
				want = []string{"start", "close"}
			case "turn":
				want = []string{"start", "turn", "delete", "close"}
			case "wait", "timeout":
				want = []string{"start", "turn", "wait", "delete", "close"}
			}
			if !reflect.DeepEqual(n.calls, want) {
				t.Fatalf("%v want %v", n.calls, want)
			}
			if raw, _ := json.Marshal(n.startConfigs[0]); string(raw) != `{"mcp_servers":{"teamup":{"enabled":false}}}` {
				t.Fatalf("first thread/start config = %s, want only the disabled override", raw)
			}
			if step == "missing teamup transport" {
				if raw, _ := json.Marshal(n.start.Config); string(raw) != `{"mcp_servers":{"teamup":{"command":"","enabled":false}}}` {
					t.Fatalf("second thread/start config = %s, want a valid disabled stdio entry", raw)
				}
			}
			if step == "success" || step == "missing teamup transport" {
				if err != nil || subject.Namespace != "codex" || subject.Value != threadID {
					t.Fatal(subject, err)
				}
			} else {
				expected := "native refusal"
				if step == "timeout" {
					expected = "Codex didn't finish setting up the conversation."
				}
				if err == nil || err.Error() != expected {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(launch.Args, []string{"app-server"}) || launch.Directory != "/folder" || n.start.Model != "model" || n.start.ReasoningEffort != "low" || n.start.Sandbox != "read-only" || n.start.BaseInstructions != "instructions" || n.start.Ephemeral {
				t.Fatal(launch, n.start)
			}
			if step != "start" && n.prompt != "Teamup created this conversation. Reply with OK." {
				t.Fatal(n.prompt)
			}
		})
	}
}
func TestStartBuildsResumeConfigAndInitialBusy(t *testing.T) {
	n := fake()
	n.thread.Status.Type = "active"
	n.thread.Turns = []codex.Turn{{ID: turnID, Status: "inProgress"}}
	a := testAdapter(t, n)
	var launch codex.LaunchOptions
	a.Launch = func(_ context.Context, o codex.LaunchOptions) (Native, error) { launch = o; return n, nil }
	limit := int64(150000)
	var appProcess localruntime.ProcessIdentity
	l := adapter.Launch{ReportProcess: func(identity localruntime.ProcessIdentity) { appProcess = identity }, Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: "/folder", Model: "model", Effort: ptr("medium"), Autocompact: &limit, Template: map[string]json.RawMessage{"sandbox": json.RawMessage(`"read-only"`)}, Env: []string{"OTHER=private", "TEAMUP_MANAGED_LINK=/socket", "TEAMUP_MANAGED_MEMBER=member", "TEAMUP_MANAGED_NONCE=nonce", "TEAMUP_MANAGED_SUBJECT=codex:" + threadID}}
	events, err := a.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), l.Subject)
	if appProcess != (localruntime.ProcessIdentity{PID: 42, Started: 123}) {
		t.Fatalf("owned process = %+v", appProcess)
	}
	select {
	case e := <-events:
		if e.Kind != adapter.Busy {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("no initial event")
	}
	if !reflect.DeepEqual(launch.Args, []string{"app-server", "-c", "model_auto_compact_token_limit=150000"}) || launch.Directory != l.Folder {
		t.Fatal(launch)
	}
	if n.resume.Model != "model" || n.resume.ReasoningEffort != "medium" || n.resume.Sandbox != "read-only" || n.resume.CWD != l.Folder {
		t.Fatal(n.resume)
	}
	raw, _ := json.Marshal(n.resume.Config)
	program, err := adapter.ManagedConnectorProgram(a.Project)
	if err != nil {
		t.Fatal(err)
	}
	expected := fmt.Sprintf(`{"mcp_servers":{"teamup":{"args":["connector","codex","mcp","--managed","--project",%q],"command":%q,"cwd":%q,"default_tools_approval_mode":"approve","env":{"TEAMUP_MANAGED_LINK":"/socket","TEAMUP_MANAGED_MEMBER":"member","TEAMUP_MANAGED_NONCE":"nonce","TEAMUP_MANAGED_SUBJECT":"codex:%s"}}}}`, a.Project, program, a.Project, threadID)
	if string(raw) != expected {
		t.Fatalf("%s", raw)
	}
	if err := a.Land(context.Background(), "r", "mail"); err == nil || err.Error() != "Codex is busy." {
		t.Fatal(err)
	}
	attached, err := a.Attach(context.Background(), l)
	if err != nil || attached != events {
		t.Fatal(err)
	}
}
func TestClassifyUsesNativeShapes(t *testing.T) {
	a := &Adapter{}
	for _, row := range []struct {
		err  error
		want adapter.Class
	}{
		{&codex.PreflightError{Code: codex.PreflightAuthRequired}, adapter.AuthRequired},
		{&codex.ControllerError{Code: -32600, Message: "codex account authentication required: login"}, adapter.AuthRequired},
		{&codex.ControllerError{Code: -32600, Message: "no rollout found for thread id " + threadID}, adapter.ConversationUnavailable},
		{errors.New("codex account authentication required"), adapter.Recoverable},
		{&codex.ControllerError{Code: -1, Message: "codex account authentication required"}, adapter.Recoverable},
	} {
		if got := a.Classify(nativeMessage(row.err)); got != row.want {
			t.Fatalf("%v: %v", row.err, got)
		}
	}
}
func TestCapabilitiesFiltersModelsAndScansOnlyTwoHundredRows(t *testing.T) {
	n := fake()
	n.models = []codex.ModelOption{{Model: "hidden", Hidden: true}, {Model: "visible", ReasoningEfforts: []string{"low", "medium"}}}
	a := testAdapter(t, n)
	next := "next"
	page := codex.ThreadListPage{NextCursor: &next}
	for i := 0; i < 50; i++ {
		page.Threads = append(page.Threads, codex.ThreadSummary{ID: threadID, SessionID: threadID, CWD: a.Project, Name: "title", Source: json.RawMessage(`"appServer"`)})
	}
	n.pages = []codex.ThreadListPage{page, page, page, page}
	caps, err := a.Capabilities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(caps.Candidates) != 200 || len(n.pages) != 0 || len(caps.Models) != 1 || caps.Models[0].Model != "visible" || !caps.Compact || !caps.AbortTurn || !caps.ChangeModel || caps.DefaultModel != nil || caps.DefaultEffort != nil || caps.Autocompact.Min != 100000 || caps.Autocompact.Max != 1000000 {
		t.Fatal(caps)
	}
	if got := strings.Join(n.calls, ","); got != "close" {
		t.Fatal(got)
	}
}

type notifyingNative struct {
	*fakeNative
	notices chan codex.Notification
}

func (n *notifyingNative) WaitNotificationAfter(ctx context.Context, _ uint64) (codex.Notification, error) {
	select {
	case e := <-n.notices:
		return e, nil
	case <-ctx.Done():
		return codex.Notification{}, ctx.Err()
	}
}
func TestNotificationsDriveBusyIdleAndProcessExit(t *testing.T) {
	n := &notifyingNative{fakeNative: fake(), notices: make(chan codex.Notification)}
	a := &Adapter{Project: adaptertest.Project(t, "/project"), Launch: func(context.Context, codex.LaunchOptions) (Native, error) { return n, nil }}
	l := adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: "/folder"}
	startCtx, cancelStart := context.WithCancel(context.Background())
	events, err := a.Start(startCtx, l)
	if err != nil {
		t.Fatal(err)
	}
	cancelStart() // The start bound is not the launched process lifetime.
	defer a.Stop(context.Background(), l.Subject)
	take := func(want adapter.EventKind) {
		t.Helper()
		select {
		case got := <-events:
			if got.Kind != want {
				t.Fatalf("%+v want %v", got, want)
			}
		case <-time.After(time.Second):
			t.Fatal("no native event")
		}
	}
	take(adapter.Idle)
	for i, method := range []string{"turn/started", "turn/completed"} {
		params, _ := json.Marshal(map[string]any{"threadId": threadID, "turn": codex.Turn{ID: turnID}})
		n.notices <- codex.Notification{Sequence: uint64(i + 1), Method: method, Params: params}
		if i == 0 {
			take(adapter.Busy)
			if err := a.Land(context.Background(), "r", "mail"); err == nil || err.Error() != "Codex is busy." {
				t.Fatal(err)
			}
		} else {
			take(adapter.Idle)
		}
	}
	close(n.done)
	take(adapter.Exited)
	if _, err := a.Attach(context.Background(), l); err == nil {
		t.Fatal("attached dead process")
	}
}

func TestCandidatesUseShortLivedController(t *testing.T) {
	n := fake()
	a := testAdapter(t, n)
	n.pages = []codex.ThreadListPage{{Threads: []codex.ThreadSummary{{ID: threadID, SessionID: threadID, CWD: a.Project, Source: json.RawMessage(`"vscode"`)}}}}
	got, err := a.Candidates(context.Background())
	if err != nil || len(got) != 1 || got[0].Conversation != threadID {
		t.Fatal(got, err)
	}
	if n.modelReads != 0 || !reflect.DeepEqual(n.calls, []string{"close"}) {
		t.Fatal(n.calls)
	}
	s := a.Static()
	if s.Models != nil || s.DefaultModel != nil || s.DefaultEffort != nil || s.Candidates != nil || !s.Compact || !s.AbortTurn || !s.ChangeModel || s.Autocompact == nil || s.Autocompact.Min != 100000 || s.Autocompact.Max != 1000000 || !reflect.DeepEqual(s.RemoveOptions, []string{"keep", "archive", "delete"}) {
		t.Fatal(s)
	}
}

func TestStartMapsOnlyActiveWriterResumeError(t *testing.T) {
	for _, message := range []string{"thread " + threadID + " already has an active writer", "another resume failure"} {
		t.Run(message, func(t *testing.T) {
			n := fake()
			cause := &codex.ControllerError{Code: -32600, Message: message}
			n.resumeErr = cause
			a := testAdapter(t, n)
			events, err := a.Start(context.Background(), adapter.Launch{Subject: adapter.Subject{Namespace: "codex", Value: threadID}, Folder: "/worker"})
			var action *adapter.UserActionError
			mapped := errors.As(err, &action)
			if mapped != strings.Contains(message, "already has an active writer") {
				t.Fatalf("mapping: %v", err)
			}
			if mapped && action.Text != "This conversation is open in another Codex window. Close it there, then add it again." {
				t.Fatal(action.Text)
			}
			if !errors.Is(err, cause) || err.Error() != message || events != nil || a.native != nil {
				t.Fatalf("lost cause or retained native: %v", err)
			}
			select {
			case <-n.done:
			default:
				t.Fatal("failed native not closed")
			}
		})
	}
}
func TestActiveWriterRemainsRecoverable(t *testing.T) {
	cause := &codex.ControllerError{Code: -32600, Message: "thread " + threadID + " already has an active writer"}
	err := &adapter.UserActionError{Text: "Close it there, then add it again.", Err: nativeMessage(cause)}
	if got := (&Adapter{}).Classify(err); got != adapter.Recoverable {
		t.Fatal(got)
	}
	if !errors.Is(err, cause) {
		t.Fatal("native cause lost")
	}
}

type slowDispositionClose struct {
	*fakeNative
	closeDeadline time.Time
}

func (n *slowDispositionClose) ArchiveThread(context.Context, string) error { return nil }

func (n *slowDispositionClose) Close(ctx context.Context) error {
	n.closeDeadline, _ = ctx.Deadline()
	// Reaping may outlast the context even when Close requests termination on time.
	time.Sleep(2 * time.Second)
	return n.fakeNative.Close(ctx)
}

func TestTemporaryDispositionReturnsByDeadlineWhileReaping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		native := &slowDispositionClose{fakeNative: fake()}
		app := testAdapter(t, native.fakeNative)
		app.Launch = func(context.Context, codex.LaunchOptions) (Native, error) { return native, nil }
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		deadline, _ := ctx.Deadline()
		if err := app.ArchiveSession(ctx, adapter.Subject{Namespace: "codex", Value: threadID}); err != nil {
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

type conversationNative struct {
	*fakeNative
	reviewed string
}

func (n *conversationNative) ReviewChanges(_ context.Context, id string) error {
	n.reviewed = id
	return nil
}
func (n *conversationNative) SetDaybreak(_ context.Context, id string, enabled bool) error {
	if id != n.thread.ID {
		return errors.New("wrong thread")
	}
	n.thread.DaybreakEnabled = &enabled
	return nil
}

func TestConversationCodexCommandsUseCurrentThread(t *testing.T) {
	native := &conversationNative{fakeNative: fake()}
	native.thread.Model = ptr("example")
	native.thread.ReasoningEffort = ptr("low")
	subject := adapter.Subject{Namespace: "codex", Value: threadID}
	app := &Adapter{native: native, subject: subject, activeTurn: turnID}
	ctx := context.Background()

	commands, err := app.Commands(ctx, subject)
	if err != nil || len(commands) != 5 {
		t.Fatalf("commands = %v, %v", commands, err)
	}
	for i, name := range []string{"status", "model", "compact", "review", "daybreak"} {
		if command := commands[i]; command.Name != name || command.Turn == nil || *command.Turn != (i == 2 || i == 3) {
			t.Fatalf("command %d = %+v", i, command)
		}
	}
	done := func(text, want string) {
		t.Helper()
		got, err := app.Send(ctx, subject, text)
		if err != nil || got.Outcome != "done" || got.Reply == nil || *got.Reply != want {
			t.Fatalf("%q = %+v, %v; want %q", text, got, err, want)
		}
	}
	done("/status", "Model example · effort low · Daybreak off · idle")
	done("/daybreak on", "Daybreak is on.")
	done("/status", "Model example · effort low · Daybreak on · idle")
	done("/daybreak off", "Daybreak is off.")
	for text, want := range map[string]string{
		"/review":        "Codex is busy.",
		"/compact":       "Codex is busy.",
		"/diff":          "Codex doesn't run /diff from here.",
		"/model missing": "Codex doesn't offer the model missing. Choose one of the models it lists.",
	} {
		var refused *adapter.UserActionError
		_, err := app.Send(ctx, subject, text)
		if !errors.As(err, &refused) || refused.Text != want {
			t.Fatalf("%q = %v; want %q", text, err, want)
		}
	}
	app.activeTurn = ""
	got, err := app.Send(ctx, subject, "/review")
	if err != nil || got.Outcome != "sent" || got.Reply != nil || native.reviewed != threadID {
		t.Fatalf("review = %+v, %v, thread %q", got, err, native.reviewed)
	}
}
