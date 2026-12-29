package antigravityadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
)

type notes struct {
	mu    sync.Mutex
	lines []string
}

func (n *notes) add(requestID, note string) {
	n.mu.Lock()
	n.lines = append(n.lines, requestID+"|"+note)
	n.mu.Unlock()
}
func (n *notes) all() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.lines...)
}

type rig struct {
	*Adapter
	notes *notes
	log   string
}

func newRig(t *testing.T, settings map[string]string) *rig {
	t.Helper()
	t.Setenv("FAKE_AGY", "1")
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("FAKE_AGY_LOG", log)
	for k, v := range settings {
		t.Setenv(k, v)
	}
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := &notes{}
	exe, _ := os.Executable()
	return &rig{Adapter: &Adapter{Executable: exe, Project: adaptertest.Project(t, project), TraceNote: n.add}, notes: n, log: log}
}

func (r *rig) logged() []string {
	data, _ := os.ReadFile(r.log)
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// methods lists the ACP methods and commands the fake saw, in order.
func (r *rig) methods() []string {
	var out []string
	for _, l := range r.logged() {
		var m struct {
			Method string `json:"method"`
		}
		if strings.HasPrefix(l, "cmd ") {
			out = append(out, l)
		} else if json.Unmarshal([]byte(l), &m) == nil && m.Method != "" {
			out = append(out, m.Method)
		}
	}
	return out
}

func (r *rig) launch(model string) adapter.Launch {
	return adapter.Launch{
		Subject: adapter.Subject{Namespace: SubjectNamespace, Value: sessionUUID}, Folder: r.Project, Model: model,
		Env: []string{"TEAMUP_MANAGED_LINK=/run/link.sock", "TEAMUP_MANAGED_MEMBER=mem_1", "TEAMUP_MANAGED_NONCE=n1", "TEAMUP_MANAGED_SUBJECT=antigravity:" + sessionUUID, "HOME=/x"},
	}
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

func (r *rig) start(t *testing.T, model string) <-chan adapter.Event {
	t.Helper()
	events, err := r.Start(ctx(t), r.launch(model))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop(context.Background(), adapter.Subject{}) })
	return events
}

// until reads events until pred matches one, returning all read.
func until(t *testing.T, events <-chan adapter.Event, pred func(adapter.Event) bool) []adapter.Event {
	t.Helper()
	var seen []adapter.Event
	timeout := time.After(20 * time.Second)
	for {
		select {
		case e := <-events:
			seen = append(seen, e)
			if pred(e) {
				return seen
			}
		case <-timeout:
			t.Fatalf("no matching event; saw %+v", seen)
		}
	}
}

func kind(k adapter.EventKind) func(adapter.Event) bool {
	return func(e adapter.Event) bool { return e.Kind == k }
}

func kinds(events []adapter.Event) []adapter.EventKind {
	var out []adapter.EventKind
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

func TestStaticIsRuleAG1(t *testing.T) {
	c := (&Adapter{}).Static()
	if fmt.Sprint(c.RemoveOptions) != "[keep delete]" || c.Compact || !c.AbortTurn || !c.ChangeModel || c.Autocompact != nil {
		t.Fatalf("static=%+v", c)
	}
	if (&Adapter{}).ID() != "antigravity-acp" {
		t.Fatal("id")
	}
}

func TestCapabilitiesListModelsInOrder(t *testing.T) {
	r := newRig(t, nil)
	c, err := r.Capabilities(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range c.Models {
		if m.Efforts == nil || len(m.Efforts) != 0 {
			t.Fatalf("efforts=%#v", m.Efforts)
		}
		ids = append(ids, m.Model)
	}
	want := []string{"gemini-4-hydrogen-high", "gemini-4-hydrogen-xhigh", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-low", "gemini-3.8-flash-high", "gemini-3.8-flash-medium", "gemini-3.8-flash-low", "claude-sonnet-4-6", "claude-opus-4-6-thinking", "gpt-oss-120b-medium"}
	if fmt.Sprint(ids) != fmt.Sprint(want) || c.DefaultModel != nil || c.DefaultEffort != nil {
		t.Fatalf("models=%v default=%v", ids, c.DefaultModel)
	}
	if got := (&Adapter{}).Static(); fmt.Sprint(got.RemoveOptions) != fmt.Sprint(c.RemoveOptions) || c.Compact || !c.AbortTurn || !c.ChangeModel {
		t.Fatalf("capabilities lost the static fields: %+v", c)
	}
}

func TestCapabilitiesFailures(t *testing.T) {
	for name, settings := range map[string]map[string]string{
		"no tab":     {"FAKE_AGY_MODELS": "gemini-a Gemini\n"},
		"repeated":   {"FAKE_AGY_MODELS": "a\tA\na\tA\n"},
		"empty id":   {"FAKE_AGY_MODELS": "\tA\n"},
		"long id":    {"FAKE_AGY_MODELS": strings.Repeat("a", 257) + "\tA\n"},
		"no line":    {"FAKE_AGY_MODELS": ""},
		"too many":   {"FAKE_AGY_MODELS": manyModels(201)},
		"non-zero":   {"FAKE_AGY_MODELS": "", "FAKE_AGY_MODELS_EXIT": "1", "FAKE_AGY_MODELS_STDERR": "boom"},
		"list error": {"FAKE_AGY_LIST": `[{"sessionId":"bad","cwd":"/x"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, settings)
			if _, err := r.Capabilities(ctx(t)); err == nil {
				t.Fatal("capabilities read succeeded")
			}
		})
	}
	r := newRig(t, map[string]string{"FAKE_AGY_MODELS": "", "FAKE_AGY_MODELS_EXIT": "1", "FAKE_AGY_MODELS_STDERR": "Error: Please sign in to view available models."})
	_, err := r.Capabilities(ctx(t))
	var command *CommandError
	if !errors.As(err, &command) || command.ExitCode != 1 || !strings.Contains(command.Stderr, "Please sign in") || r.Classify(err) != adapter.AuthRequired {
		t.Fatalf("err=%v", err)
	}
}

func manyModels(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "m%d\tM\n", i)
	}
	return b.String()
}

func listRows(project string, rows ...[2]string) string { // id suffix, folder|updatedAt
	var out []map[string]string
	for _, r := range rows {
		folder, at, _ := strings.Cut(r[1], "|")
		if folder == "" {
			folder = project
		}
		out = append(out, map[string]string{"sessionId": fmt.Sprintf("%08s-0000-4000-8000-000000000000", r[0]), "cwd": folder, "title": "t" + r[0], "updatedAt": at})
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func TestCandidatesAreTheProjectsRowsNewestFirst(t *testing.T) {
	r := newRig(t, nil)
	rows := listRows(r.Project,
		[2]string{"a", "|2026-11-29T01:00:00Z"}, [2]string{"b", t.TempDir() + "|2026-11-29T05:00:00Z"},
		[2]string{"c", "|2026-11-29T03:00:00Z"}, [2]string{"d", "|not a time"}, [2]string{"e", "|2026-11-29T02:00:00Z"})
	t.Setenv("FAKE_AGY_LIST", rows)
	cs, err := r.Candidates(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, c := range cs {
		order = append(order, c.Conversation[:8])
		if c.Folder != r.Project || !strings.HasPrefix(c.Title, "t") {
			t.Fatalf("candidate %+v", c)
		}
	}
	if got := strings.Join(order, ","); got != "0000000c,0000000e,0000000a,0000000d" {
		t.Fatalf("order=%s", got)
	}
	r.MaxCandidates = 2
	if cs, err = r.Candidates(ctx(t)); err != nil || len(cs) != 2 || cs[1].Conversation[:8] != "0000000e" {
		t.Fatalf("cut: %v %v", cs, err)
	}
	subject, folder, err := r.Adopt(ctx(t), cs[0].Conversation)
	if err != nil || subject != (adapter.Subject{Namespace: "antigravity", Value: cs[0].Conversation}) || folder != r.Project {
		t.Fatalf("adopt: %v %v %v", subject, folder, err)
	}
	unlisted := "00000000-0000-4000-8000-0000000000ff"
	_, _, err = r.Adopt(ctx(t), unlisted)
	var action *adapter.UserActionError
	if !errors.As(err, &action) || action.Text != "The conversation "+unlisted+" can't be opened." {
		t.Fatalf("adopt unlisted: %v", err)
	}
}

func TestCreate(t *testing.T) {
	r := newRig(t, nil)
	s, err := r.Create(ctx(t), r.Project, nil, "gemini-3.8-flash-low", nil)
	if err != nil || s != (adapter.Subject{Namespace: "antigravity", Value: sessionUUID}) {
		t.Fatalf("create: %v %v", s, err)
	}
	if got := strings.Join(r.methods(), ","); got != "initialize,session/new,session/set_model" {
		t.Fatalf("calls=%s", got)
	}
	if !strings.Contains(strings.Join(r.logged(), "\n"), `"modelId":"gemini-3.8-flash-low"`) || !strings.Contains(r.logged()[1], `"mcpServers":[]`) {
		t.Fatalf("log=%v", r.logged())
	}
}

func TestCreateRefusedModelDeletesTheConversation(t *testing.T) {
	r := newRig(t, map[string]string{"FAKE_AGY_REFUSE_MODELS": "nope"})
	_, err := r.Create(ctx(t), r.Project, nil, "nope", nil)
	var action *adapter.UserActionError
	if !errors.As(err, &action) || action.Text != "Antigravity doesn't offer the model nope." {
		t.Fatalf("err=%v", err)
	}
	if got := strings.Join(r.methods(), ","); got != "initialize,session/new,session/set_model,cmd conversations clean --yes "+sessionUUID {
		t.Fatalf("calls=%s", got)
	}
}

func TestCreateWithEffortStartsNothing(t *testing.T) {
	r := newRig(t, nil)
	effort := "high"
	if _, err := r.Create(ctx(t), r.Project, nil, "m", &effort); !errors.Is(err, adapter.ErrUnsupported) {
		t.Fatalf("err=%v", err)
	}
	if len(r.logged()) != 0 {
		t.Fatalf("started: %v", r.logged())
	}
}

func TestStartLoadsWithTeamupToolsAndSetsModelAndMode(t *testing.T) {
	r := newRig(t, nil)
	var appProcess localruntime.ProcessIdentity
	l := r.launch("gemini-3.8-flash-low")
	l.ReportProcess = func(identity localruntime.ProcessIdentity) { appProcess = identity }
	events, err := r.Start(ctx(t), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop(context.Background(), adapter.Subject{}) })
	if appProcess.PID <= 0 || appProcess.PID == os.Getpid() || appProcess.Started == 0 {
		t.Fatalf("owned process = %+v", appProcess)
	}
	got := until(t, events, kind(adapter.Idle))
	if len(got) != 1 {
		t.Fatalf("events before Idle: %+v (replayed frames must give none)", got)
	}
	log := r.logged()
	load := log[1]
	program, err := adapter.ManagedConnectorProgram(r.Project)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`"mcpServers":[{"name":"teamup","command":%q,"args":["connector","antigravity","mcp","--managed","--project",%q],"env":[{"name":"TEAMUP_MANAGED_LINK","value":"/run/link.sock"},{"name":"TEAMUP_MANAGED_MEMBER","value":"mem_1"},{"name":"TEAMUP_MANAGED_NONCE","value":"n1"},{"name":"TEAMUP_MANAGED_SUBJECT","value":"antigravity:%s"}]}]`, program, r.Project, sessionUUID)
	if !strings.Contains(load, want) {
		t.Fatalf("load=%s", load)
	}
	if got := strings.Join(r.methods()[:4], ","); got != "initialize,session/load,session/set_model,session/set_mode" {
		t.Fatalf("calls=%s", got)
	}
	model, effort, err := r.ReadModel(ctx(t), adapter.Subject{})
	if err != nil || model != "gemini-3.8-flash-low" || effort != nil {
		t.Fatalf("model=%q %v %v", model, effort, err)
	}
}

func TestStartLeavesAMatchingModelAndModeAlone(t *testing.T) {
	r := newRig(t, map[string]string{"FAKE_AGY_CURRENT_MODEL": "gemini-3.8-flash-low", "FAKE_AGY_CURRENT_MODE": "auto"})
	until(t, r.start(t, "gemini-3.8-flash-low"), kind(adapter.Idle))
	if got := strings.Join(r.methods()[:2], ","); got != "initialize,session/load" {
		t.Fatalf("calls=%s", got)
	}
	for _, m := range r.methods() {
		if m == "session/set_model" || m == "session/set_mode" {
			t.Fatalf("unneeded %s", m)
		}
	}
}

func TestStartWithoutAutoMode(t *testing.T) {
	r := newRig(t, map[string]string{"FAKE_AGY_MODES": `["default","plan"]`})
	_, err := r.Start(ctx(t), r.launch("gemini-4-hydrogen-high"))
	var action *adapter.UserActionError
	if !errors.As(err, &action) || action.Text != "Antigravity doesn't offer the auto mode Teamup needs." || r.Classify(err) != adapter.Recoverable {
		t.Fatalf("err=%v", err)
	}
	if _, _, err := r.ReadModel(ctx(t), adapter.Subject{}); err == nil {
		t.Fatal("a failed start left a process")
	}
}

func TestStartSignedOutIsAuthRequired(t *testing.T) {
	r := newRig(t, map[string]string{"FAKE_AGY_LOAD_ERROR": "-32603:Failed to read session x", "FAKE_AGY_MODELS": "", "FAKE_AGY_MODELS_EXIT": "1", "FAKE_AGY_MODELS_STDERR": "Error: Please sign in to view available models. Launch the CLI without arguments to sign in."})
	_, err := r.Start(ctx(t), r.launch(""))
	if err == nil || r.Classify(err) != adapter.AuthRequired {
		t.Fatalf("err=%v class=%v", err, r.Classify(err))
	}
	for _, m := range r.methods() {
		if m == "cmd usage" {
			t.Fatal("a usage read ran for a worker that never loaded")
		}
	}
	// A recoverable load error with a signed-in models read stays the load error.
	r = newRig(t, map[string]string{"FAKE_AGY_LOAD_ERROR": "-32603:Failed to read session x", "FAKE_AGY_MODELS": recordedModels, "FAKE_AGY_MODELS_EXIT": "0"})
	if _, err = r.Start(ctx(t), r.launch("")); err == nil || r.Classify(err) != adapter.Recoverable {
		t.Fatalf("err=%v", err)
	}
}

func TestStartLoadErrorsAreClassified(t *testing.T) {
	for load, want := range map[string]adapter.Class{
		"-32002:Session not found: " + sessionUUID: adapter.ConversationUnavailable,
		"-32000:Authentication required":           adapter.AuthRequired,
	} {
		r := newRig(t, map[string]string{"FAKE_AGY_LOAD_ERROR": load})
		_, err := r.Start(ctx(t), r.launch(""))
		if err == nil || r.Classify(err) != want {
			t.Fatalf("%s: err=%v class=%v", load, err, r.Classify(err))
		}
	}
}

func TestPermissionsAreAnsweredAllowOnce(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	until(t, events, kind(adapter.Idle))
	if err := r.Land(ctx(t), "req_1", "permission please"); err != nil {
		t.Fatal(err)
	}
	until(t, events, func(e adapter.Event) bool { return e.Kind == adapter.Idle && e.RequestID == "req_1" })
	if !strings.Contains(strings.Join(r.logged(), "\n"), `permission answer {"outcome":{"outcome":"selected","optionId":"allow"}}`) {
		t.Fatalf("log=%v", r.logged())
	}
	if got := r.notes.all(); len(got) != 1 || got[0] != "req_1|Antigravity asked to run a tool; Teamup allowed it once." {
		t.Fatalf("notes=%v", got)
	}
	if err := r.Land(ctx(t), "req_2", "nopermission please"); err != nil {
		t.Fatal(err)
	}
	until(t, events, func(e adapter.Event) bool { return e.Kind == adapter.Idle && e.RequestID == "req_2" })
	if !strings.Contains(strings.Join(r.logged(), "\n"), `permission answer {"outcome":{"outcome":"cancelled"}}`) {
		t.Fatalf("log=%v", r.logged())
	}
	notes := r.notes.all()
	if last := notes[len(notes)-1]; last != "req_2|Antigravity asked to run a tool without an allow-once choice; Teamup cancelled it." {
		t.Fatalf("notes=%v", notes)
	}
}

func TestLandTakesInAndEnds(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	until(t, events, kind(adapter.Idle))
	if err := r.Land(ctx(t), "req_1", "hello"); err != nil {
		t.Fatal(err)
	}
	seen := until(t, events, func(e adapter.Event) bool { return e.Kind == adapter.Idle })
	var order []string
	for _, e := range seen {
		switch e.Kind {
		case adapter.Busy, adapter.Taken, adapter.Idle:
			order = append(order, fmt.Sprint(e.Kind, e.RequestID))
		}
	}
	if got := strings.Join(order, " "); got != fmt.Sprint(adapter.Busy, "")+" "+fmt.Sprint(adapter.Taken, "req_1")+" "+fmt.Sprint(adapter.Idle, "req_1") {
		t.Fatalf("order=%s (%+v)", got, kinds(seen))
	}
}

func TestAbortAndBusy(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	until(t, events, kind(adapter.Idle))
	if err := r.AbortTurn(ctx(t), adapter.Subject{}); err == nil || err.Error() != "The worker has no task running." {
		t.Fatalf("abort with no prompt: %v", err)
	}
	if err := r.Land(ctx(t), "req_1", "long task"); err != nil {
		t.Fatal(err)
	}
	until(t, events, kind(adapter.Taken))
	if err := r.Land(ctx(t), "req_2", "again"); err == nil || err.Error() != "Antigravity is busy." {
		t.Fatalf("second land: %v", err)
	}
	if err := r.AbortTurn(ctx(t), adapter.Subject{}); err != nil {
		t.Fatal(err)
	}
	until(t, events, func(e adapter.Event) bool { return e.Kind == adapter.Idle && e.RequestID == "req_1" })
	if !strings.Contains(strings.Join(r.logged(), "\n"), `"method":"session/cancel"`) {
		t.Fatal("no session/cancel written")
	}
}

func TestStoppedOperations(t *testing.T) {
	a := &Adapter{}
	for _, err := range []error{a.Land(context.Background(), "r", "m"), a.AbortTurn(context.Background(), adapter.Subject{}), a.SetModel(context.Background(), adapter.Subject{}, "m", nil)} {
		if err == nil || err.Error() != "Antigravity is not running." {
			t.Fatalf("err=%v", err)
		}
	}
	if _, _, err := a.ReadModel(context.Background(), adapter.Subject{}); err == nil || err.Error() != "Antigravity is not running." {
		t.Fatalf("read: %v", err)
	}
}

func TestSetModel(t *testing.T) {
	r := newRig(t, map[string]string{"FAKE_AGY_REFUSE_MODELS": "nope"})
	until(t, r.start(t, ""), kind(adapter.Idle))
	if err := r.SetModel(ctx(t), adapter.Subject{}, "gemini-3.8-flash-low", nil); err != nil {
		t.Fatal(err)
	}
	if m, e, err := r.ReadModel(ctx(t), adapter.Subject{}); err != nil || m != "gemini-3.8-flash-low" || e != nil {
		t.Fatalf("read: %q %v %v", m, e, err)
	}
	if err := r.SetModel(ctx(t), adapter.Subject{}, "nope", nil); err == nil {
		t.Fatal("refused model accepted")
	}
	if m, _, _ := r.ReadModel(ctx(t), adapter.Subject{}); m != "gemini-3.8-flash-low" {
		t.Fatalf("model changed to %q", m)
	}
	before := len(r.logged())
	effort := "high"
	if err := r.SetModel(ctx(t), adapter.Subject{}, "gemini-4-hydrogen-low", &effort); !errors.Is(err, adapter.ErrUnsupported) || len(r.logged()) != before {
		t.Fatalf("effort: %v", err)
	}
}

func TestContextAndActivityAreLiveOnly(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	seen := until(t, events, func(e adapter.Event) bool { return e.Kind == adapter.Context })
	last := seen[len(seen)-1]
	if last.Context.UsedTokens != 100 || last.Context.WindowTokens == nil || *last.Context.WindowTokens != 1048576 {
		t.Fatalf("context=%+v", last.Context)
	}
	for i, e := range seen {
		if e.Kind == adapter.Activity || (e.Kind == adapter.Context && i != len(seen)-1) {
			t.Fatalf("replayed frame gave %+v", e)
		}
	}
	if err := r.Land(ctx(t), "req_1", "hello"); err != nil {
		t.Fatal(err)
	}
	seen = until(t, events, kind(adapter.Activity))
	if a := seen[len(seen)-1].Activity; a == nil || *a == "" {
		t.Fatalf("activity=%v", a)
	}
	seen = until(t, events, func(e adapter.Event) bool { return e.Kind == adapter.Context })
	if c := seen[len(seen)-1].Context; c.UsedTokens != 9934 {
		t.Fatalf("context=%+v", c)
	}
}

func TestUsageWindowsAreReportedAtStart(t *testing.T) {
	r := newRig(t, nil)
	seen := until(t, r.start(t, ""), kind(adapter.Limits))
	w := seen[len(seen)-1].Windows
	if len(w) != 3 || w[0].BucketID != "antigravity.gemini-models" || w[0].BucketLabel != "Gemini Models" || w[0].Slot != "weekly" || w[0].UsedPercent != 2 || w[0].ResetsAt.IsZero() {
		t.Fatalf("windows=%+v", w)
	}
	if w[2].BucketID != "antigravity.claude-and-gpt-models" || w[2].Slot != "five_hour" || w[2].WindowMinutes != 300 || !w[2].ResetsAt.IsZero() || w[2].UsedPercent != 0 || w[2].Source != "antigravity.usage" {
		t.Fatalf("window=%+v", w[2])
	}
}

func TestParseUsageSkipsWhatItCannotRead(t *testing.T) {
	var skipped []string
	good := "Gemini Models\tWeekly Limit Remaining\t98%\t2026-12-06T00:55:54Z"
	input := strings.Join([]string{good, good, "Odd\tMonthly Limit Remaining\t1%\t2026-12-06T00:55:54Z", "short\tline", strings.Repeat("g", 129) + "\tWeekly Limit Remaining\t1%\t2026-12-06T00:55:54Z", "G\tWeekly Limit Remaining\t100%\tnever"}, "\n")
	w := parseUsage(input, time.Unix(1, 0), func(l string) { skipped = append(skipped, l) })
	if len(w) != 1 || len(skipped) != 5 {
		t.Fatalf("windows=%d skipped=%d", len(w), len(skipped))
	}
}

func TestPromptErrorAtZeroPercentIsLimited(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	until(t, events, kind(adapter.Limits))
	t.Setenv("FAKE_AGY_USAGE", "Gemini Models\tWeekly Limit Remaining\t0%\t2026-12-06T00:55:54Z\nClaude and GPT models\tFive Hour Limit Remaining\t0%\t2026-12-02T00:00:00Z\n")
	if err := r.Land(ctx(t), "req_1", "fail now"); err != nil {
		t.Fatal(err)
	}
	seen := until(t, events, kind(adapter.Limited))
	var order []adapter.EventKind
	for _, e := range seen {
		if e.Kind == adapter.Busy || e.Kind == adapter.Taken || e.Kind == adapter.Limited {
			order = append(order, e.Kind)
		}
	}
	limited := seen[len(seen)-1]
	if fmt.Sprint(order) != fmt.Sprint([]adapter.EventKind{adapter.Busy, adapter.Taken, adapter.Limited}) || limited.RequestID != "req_1" || !limited.ResetAt.Equal(time.Date(2026, 12, 6, 0, 55, 54, 0, time.UTC)) {
		t.Fatalf("seen=%+v", kinds(seen))
	}
	last := string(limited.RawFrames[len(limited.RawFrames)-1])
	if len(limited.RawFrames) < 2 || !strings.Contains(string(limited.RawFrames[0]), `"session/update"`) || !strings.Contains(last, `"code":-32603`) {
		t.Fatalf("frames=%q", limited.RawFrames)
	}
}

func TestPromptErrorAtZeroPercentResetsAtTheLaterWindow(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	until(t, events, kind(adapter.Limits))
	t.Setenv("FAKE_AGY_USAGE", "Claude and GPT models\tFive Hour Limit Remaining\t0%\t2026-12-02T00:00:00Z\nGemini Models\tWeekly Limit Remaining\t0%\t2026-12-06T00:55:54Z\nOther\tFive Hour Limit Remaining\t0%\t2026-12-03T00:00:00Z\n")
	if err := r.Land(ctx(t), "req_1", "fail now"); err != nil {
		t.Fatal(err)
	}
	seen := until(t, events, kind(adapter.Limited))
	if got := seen[len(seen)-1].ResetAt; !got.Equal(time.Date(2026, 12, 6, 0, 55, 54, 0, time.UTC)) {
		t.Fatalf("ResetAt=%v", got)
	}
}

func TestUnreadableUsageLineIsLoggedOncePerProcess(t *testing.T) {
	var buf strings.Builder
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	r := newRig(t, map[string]string{"FAKE_AGY_USAGE": "garbled line\n" + recordedUsage})
	events := r.start(t, "")
	until(t, events, kind(adapter.Limits))
	if err := r.Land(ctx(t), "req_1", "fail now"); err != nil {
		t.Fatal(err)
	}
	until(t, events, kind(adapter.Error))
	if n := strings.Count(buf.String(), "garbled line"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, buf.String())
	}
}

func TestPromptErrorWithWindowsLeftIsAnError(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	until(t, events, kind(adapter.Limits))
	if err := r.Land(ctx(t), "req_1", "fail now"); err != nil {
		t.Fatal(err)
	}
	seen := until(t, events, kind(adapter.Error))
	e := seen[len(seen)-1]
	var remote *acp.ControllerError
	if !errors.As(e.Err, &remote) || remote.Code != -32603 || e.TraceNote != "Antigravity's prompt failed: JSON-RPC -32603" || r.Classify(e.Err) != adapter.Recoverable {
		t.Fatalf("event=%+v", e)
	}
}

func TestPromptErrorWithLateUsageReadIsAnError(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	until(t, events, kind(adapter.Limits))
	r.SetUsageBound(300 * time.Millisecond)
	t.Setenv("FAKE_AGY_USAGE_HANG", "1")
	if err := r.Land(ctx(t), "req_1", "fail now"); err != nil {
		t.Fatal(err)
	}
	seen := until(t, events, kind(adapter.Error))
	if e := seen[len(seen)-1]; e.TraceNote != "Antigravity's usage couldn't be read; the turn's end was judged from its answer alone." {
		t.Fatalf("note=%q", e.TraceNote)
	}
}

func TestFailedUsagePollReportsUsageFailureAndNoLimits(t *testing.T) {
	r := newRig(t, map[string]string{"FAKE_AGY_USAGE_EXIT": "1", "FAKE_AGY_USAGE": ""})
	var mu sync.Mutex
	var failures []error
	l := r.launch("")
	l.UsageFailure = func(err error) { mu.Lock(); failures = append(failures, err); mu.Unlock() }
	events, err := r.Start(ctx(t), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Stop(context.Background(), adapter.Subject{}) })
	seen := until(t, events, kind(adapter.Idle))
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(failures)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	var ce *CommandError
	if len(failures) != 1 || !errors.As(failures[0], &ce) || ce.ExitCode != 1 {
		t.Fatalf("failures=%v", failures)
	}
	if got := r.notes.all(); len(got) != 0 {
		t.Fatalf("notes=%v", got)
	}
	for _, e := range seen {
		if e.Kind == adapter.Limits {
			t.Fatal("Limits from a failed read")
		}
	}
}

func TestClassify(t *testing.T) {
	a := &Adapter{}
	remote := func(code int64, message string) error {
		return fmt.Errorf("wrapped: %w", &acp.ControllerError{Kind: acp.ErrorRemote, Code: code, Message: message})
	}
	for name, tc := range map[string]struct {
		err  error
		want adapter.Class
	}{
		"not found":     {remote(-32002, "Session not found: ffffffff-ffff-4fff-8fff-ffffffffffff"), adapter.ConversationUnavailable},
		"auth":          {remote(-32000, "Authentication required"), adapter.AuthRequired},
		"auth longer":   {remote(-32000, "Authentication required here"), adapter.Recoverable},
		"read failed":   {remote(-32603, "Failed to read session x; retry, or load it with session/load"), adapter.Recoverable},
		"unknown model": {remote(-32602, "Unknown model ID: x"), adapter.Recoverable},
		"signed out":    {&CommandError{Command: "models", ExitCode: 1, Stderr: "Fetching available models...\nError: Please sign in to view available models.\n"}, adapter.AuthRequired},
		"models failed": {&CommandError{Command: "models", ExitCode: 1, Stderr: "network"}, adapter.Recoverable},
		"other":         {errors.New("quota"), adapter.Recoverable},
	} {
		if got := a.Classify(tc.err); got != tc.want {
			t.Errorf("%s: class=%v want %v", name, got, tc.want)
		}
	}
}

func TestDeleteAndTheRest(t *testing.T) {
	r := newRig(t, nil)
	s := adapter.Subject{Namespace: "antigravity", Value: sessionUUID}
	if err := r.DeleteSession(ctx(t), s); err != nil {
		t.Fatal(err)
	}
	if got := r.methods(); len(got) != 1 || got[0] != "cmd conversations clean --yes "+sessionUUID {
		t.Fatalf("calls=%v", got)
	}
	r = newRig(t, map[string]string{"FAKE_AGY_CLEAN_EXIT": "1", "FAKE_AGY_CLEAN_STDERR": "Error: conversation \"" + sessionUUID + "\" not found\n"})
	if err := r.DeleteSession(ctx(t), s); err != nil {
		t.Fatalf("not-found is done: %v", err)
	}
	r = newRig(t, map[string]string{"FAKE_AGY_CLEAN_EXIT": "2", "FAKE_AGY_CLEAN_STDERR": "disk"})
	err := r.DeleteSession(ctx(t), s)
	var command *CommandError
	if !errors.As(err, &command) || command.ExitCode != 2 || command.Stderr != "disk" {
		t.Fatalf("err=%v", err)
	}
	r = newRig(t, nil)
	if !errors.Is(r.Compact(ctx(t), s), adapter.ErrUnsupported) || !errors.Is(r.ArchiveSession(ctx(t), s), adapter.ErrUnsupported) {
		t.Fatal("compact/archive")
	}
	if err := r.Stop(ctx(t), s); err != nil || r.Stop(ctx(t), s) != nil {
		t.Fatal("stop without a process")
	}
	if v := r.AppVersion(ctx(t)); v != "1.5.19" {
		t.Fatalf("version=%q", v)
	}
}

func TestStopTwiceAfterStart(t *testing.T) {
	r := newRig(t, nil)
	until(t, r.start(t, ""), kind(adapter.Idle))
	s := adapter.Subject{Namespace: "antigravity", Value: sessionUUID}
	if err := r.Stop(ctx(t), s); err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(ctx(t), s); err != nil {
		t.Fatal(err)
	}
	if err := r.Land(ctx(t), "r", "m"); err == nil {
		t.Fatal("land after stop")
	}
}

func TestExitedIsReported(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	until(t, events, kind(adapter.Idle))
	r.mu.Lock()
	n := r.native
	r.mu.Unlock()
	_ = n.Close(context.Background())
	until(t, events, kind(adapter.Exited))
}
