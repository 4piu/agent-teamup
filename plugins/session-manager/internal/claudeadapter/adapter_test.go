package claudeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter/adaptertest"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"github.com/google/uuid"
)

func (*fakeNative) ProcessIdentity() nativeprocess.Identity {
	return nativeprocess.Identity{PID: 42, StartTicks: 123}
}

type fakeNative struct {
	done     chan struct{}
	calls    []string
	settings claude.AppliedSettings
	models   []claude.ModelOption
}

func (n *fakeNative) ListModels(context.Context) ([]claude.ModelOption, error) {
	n.calls = append(n.calls, "list_models")
	return n.models, nil
}
func (n *fakeNative) GetAppliedSettings(context.Context) (claude.AppliedSettings, error) {
	n.calls = append(n.calls, "get_settings")
	return n.settings, nil
}
func (n *fakeNative) ApplyModelSettings(_ context.Context, m string, e *string) (claude.AppliedSettings, error) {
	n.calls = append(n.calls, "apply_flag_settings")
	n.settings.Model = &m
	n.settings.Effort = e
	return n.settings, nil
}
func (n *fakeNative) Land(context.Context, string, string) error {
	n.calls = append(n.calls, "land")
	return nil
}
func (n *fakeNative) AbortTurn(context.Context) error {
	n.calls = append(n.calls, "interrupt")
	return nil
}
func (n *fakeNative) Close(context.Context) error {
	select {
	case <-n.done:
		return nil
	default:
		close(n.done)
		n.calls = append(n.calls, "close")
		return nil
	}
}
func (n *fakeNative) Done() <-chan struct{} { return n.done }
func text(s string) *string                 { return &s }

func TestClaudeLifecycleHasNoCreateEffectAndAttachNeverLaunches(t *testing.T) {
	dir := t.TempDir()
	config := t.TempDir()
	var launches []claude.LaunchOptions
	var natives []*fakeNative
	a := &Adapter{Executable: "/fake/claude", Project: adaptertest.Project(t, dir), ConfigDir: config, Launch: func(ctx context.Context, o claude.LaunchOptions) (Native, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		launches = append(launches, o)
		n := &fakeNative{done: make(chan struct{})}
		natives = append(natives, n)
		return n, nil
	}}
	s, err := a.Create(context.Background(), dir, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	id, e := uuid.Parse(s.Value)
	if e != nil || id.Version() != 4 || s.Namespace != Namespace || len(launches) != 0 {
		t.Fatal(s, launches)
	}
	var appProcess localruntime.ProcessIdentity
	l := adapter.Launch{ReportProcess: func(identity localruntime.ProcessIdentity) { appProcess = identity }, Subject: s, Folder: dir, Model: "model-a", Effort: text("high"), Template: map[string]json.RawMessage{"approval_policy": json.RawMessage(`"never"`), "base_instructions": json.RawMessage(`"Keep evidence."`), "sandbox": json.RawMessage(`"read-only"`)}, Env: []string{"TEAMUP_MANAGED_NONCE=fresh"}}
	if _, err = a.Attach(context.Background(), l); err == nil {
		t.Fatal("adopted a foreign process")
	}
	events, err := a.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), s)
	if appProcess != (localruntime.ProcessIdentity{PID: 42, Started: 123}) {
		t.Fatalf("owned process = %+v", appProcess)
	}
	program, err := adapter.ManagedConnectorProgram(a.Project)
	if err != nil {
		t.Fatal(err)
	}
	mcpConfig := fmt.Sprintf(`{"mcpServers":{"teamup":{"command":%q,"args":["connector","claude","mcp","--managed","--project",%q]}}}`, program, dir)
	args := append(streamArgs(), "--model", "model-a", "--effort", "high", "--permission-mode", "bypassPermissions", "--allow-dangerously-skip-permissions", "--append-system-prompt", "Keep evidence.", "--mcp-config", mcpConfig, "--allowedTools", "mcp__teamup__*", "--session-id", s.Value)
	if !reflect.DeepEqual(launches[0].Args, args) || !reflect.DeepEqual(launches[0].Environment, l.Env) || !launches[0].Managed || launches[0].CloseGrace != 5*time.Second {
		t.Fatal(launches[0])
	}
	attached, err := a.Attach(context.Background(), l)
	if err != nil || attached != events || len(launches) != 1 {
		t.Fatal(err, len(launches))
	}
	launches[0].Observe("busy", nil)
	if e := <-events; e.Kind != adapter.Busy {
		t.Fatal(e)
	}
	launches[0].Observe("idle", nil)
	if e := <-events; e.Kind != adapter.Idle {
		t.Fatal(e)
	}
	if err = a.Stop(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if err = a.Stop(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(natives[0].calls, []string{"close"}) {
		t.Fatal(natives[0].calls)
	}
	slug := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, dir)
	folder := filepath.Join(config, "projects", slug)
	os.MkdirAll(folder, 0700)
	os.WriteFile(filepath.Join(folder, s.Value+".jsonl"), []byte("{}\n"), 0600)
	if _, err = a.Start(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	last := launches[1].Args
	if last[len(last)-2] != "--resume" {
		t.Fatal(last)
	}
	for _, call := range []func(context.Context, adapter.Subject) error{a.ArchiveSession, a.Compact} {
		if !errors.Is(call(context.Background(), s), adapter.ErrUnsupported) {
			t.Fatal("unsupported operation had an effect")
		}
	}
}

func TestClaudeStartApprovalPolicy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy json.RawMessage
		err    string
	}{
		{name: "never", policy: json.RawMessage(`"never"`)},
		{name: "absent"},
		{name: "other", policy: json.RawMessage(`"auto"`), err: "managed approval_policy must be never"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args []string
			launched := false
			a := &Adapter{Project: adaptertest.Project(t, t.TempDir()), ConfigDir: t.TempDir(), Launch: func(_ context.Context, o claude.LaunchOptions) (Native, error) {
				launched = true
				args = o.Args
				return &fakeNative{done: make(chan struct{})}, nil
			}}
			subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
			template := map[string]json.RawMessage{}
			if tc.policy != nil {
				template["approval_policy"] = tc.policy
			}
			_, err := a.Start(context.Background(), adapter.Launch{Subject: subject, Folder: a.Project, Template: template})
			defer a.Stop(context.Background(), subject)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err || launched {
					t.Fatalf("Start error=%v launched=%t; want %q before launch", err, launched, tc.err)
				}
				return
			}
			if err != nil || !launched {
				t.Fatalf("Start error=%v launched=%t", err, launched)
			}
			var permissions []string
			for i, arg := range args {
				switch arg {
				case "--permission-mode":
					if i+1 >= len(args) {
						t.Fatalf("permission mode has no value: %v", args)
					}
					permissions = append(permissions, arg, args[i+1])
				case "--allow-dangerously-skip-permissions":
					permissions = append(permissions, arg)
				}
			}
			want := []string{"--permission-mode", "bypassPermissions", "--allow-dangerously-skip-permissions"}
			if !reflect.DeepEqual(permissions, want) {
				t.Fatalf("permission flags=%v; want %v", permissions, want)
			}
		})
	}
}

func TestCapabilityProbeAndCandidateEvidence(t *testing.T) {
	dir := t.TempDir()
	config := t.TempDir()
	folder := filepath.Join(config, "projects", folderSlug(dir))
	os.MkdirAll(folder, 0700)
	id := uuid.NewString()
	raw, _ := json.Marshal(map[string]any{"type": "user", "cwd": dir, "message": map[string]any{"role": "user", "content": strings.Repeat("é", 140)}})
	os.WriteFile(filepath.Join(folder, id+".jsonl"), append(raw, '\n'), 0600)
	n := &fakeNative{done: make(chan struct{}), models: []claude.ModelOption{{Value: "model", Efforts: []string{"low", "high"}}}, settings: claude.AppliedSettings{Model: text("model"), Effort: text("high")}}
	a := &Adapter{Executable: "claude", Project: adaptertest.Project(t, dir), ConfigDir: config, Launch: func(ctx context.Context, o claude.LaunchOptions) (Native, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 15*time.Second || !reflect.DeepEqual(o.Args, streamArgs()) || o.ExpectedSessionID != "" {
			t.Fatal(o, deadline)
		}
		return n, nil
	}}
	caps, err := a.Capabilities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(n.calls, []string{"list_models", "get_settings", "close"}) || !reflect.DeepEqual(caps.RemoveOptions, []string{"keep", "delete"}) || caps.Compact || !caps.AbortTurn || len(caps.Candidates) != 1 || len(caps.Candidates[0].Title) != 256 || caps.Candidates[0].Folder != dir {
		t.Fatal(n.calls, caps)
	}
	s, got, err := a.Adopt(context.Background(), id)
	if err != nil || s.Namespace != Namespace || s.Value != id || got != dir {
		t.Fatal(s, got, err)
	}
	os.Remove(filepath.Join(folder, id+".jsonl"))
	_, _, err = a.Adopt(context.Background(), id)
	if a.Classify(err) != adapter.ConversationUnavailable {
		t.Fatal(err)
	}
	if a.Classify(errors.New("quota authentication_failed")) != adapter.Recoverable {
		t.Fatal("classified error prose")
	}
}

func TestCandidateLimitKeepsOnlyNewestTwoHundred(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "projects", "project")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 201; i++ {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		file := filepath.Join(folder, id+".jsonl")
		if err := os.WriteFile(file, []byte(fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"Hello"}}`+"\n", root)), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(int64(i), 0)
		if err := os.Chtimes(file, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	a := &Adapter{ConfigDir: root}
	got, err := a.candidates(context.Background())
	if err != nil || len(got) != 200 {
		t.Fatal(len(got), err)
	}
	for i, c := range got {
		if c.Conversation != fmt.Sprintf("00000000-0000-4000-8000-%012d", 200-i) {
			t.Fatal(i, c)
		}
	}
}

func TestMaxCandidatesBoundsTheListAndSkippedFilesDoNotCount(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "projects", "project")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		cwd := root
		if i >= 55 {
			cwd = "relative" // newest files are skipped: no absolute folder
		}
		file := filepath.Join(folder, id+".jsonl")
		if err := os.WriteFile(file, []byte(fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"Hello"}}`+"\n", cwd)), 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(int64(i), 0)
		if err := os.Chtimes(file, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	got, err := (&Adapter{ConfigDir: root, MaxCandidates: 50}).candidates(context.Background())
	if err != nil || len(got) != 50 || got[0].Conversation != "00000000-0000-4000-8000-000000000054" {
		t.Fatal(len(got), err)
	}
}

// A conversation file that can't be read refuses the start with the frozen
// text, as a user-visible failure the worker recovers from.
func TestClaudeStartRefusedWhenTranscriptUnreadable(t *testing.T) {
	project, config := t.TempDir(), t.TempDir()
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	a := &Adapter{Executable: os.Args[0], Project: adaptertest.Project(t, project), ConfigDir: config}
	path := a.transcriptPath(subject.Value, project)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	lockTranscriptForTest(t, path)
	_, err := a.Start(context.Background(), adapter.Launch{Subject: subject, Folder: project, Template: map[string]json.RawMessage{}})
	var action *adapter.UserActionError
	if !errors.As(err, &action) || action.Text != "Claude Code's conversation file couldn't be read. The details are in the host's log." {
		t.Fatalf("Start error = %v", err)
	}
	if a.Classify(err) != adapter.Recoverable {
		t.Fatalf("class = %v, want Recoverable", a.Classify(err))
	}
}

// A turn the transcript couldn't judge reaches the host as Idle or Limited
// with the request and the note, nothing else changed.
func TestClaudeTurnNoteReachesTheEvent(t *testing.T) {
	var opts claude.LaunchOptions
	project := t.TempDir()
	a := &Adapter{Project: adaptertest.Project(t, project), ConfigDir: t.TempDir(), Launch: func(_ context.Context, o claude.LaunchOptions) (Native, error) {
		opts = o
		return &fakeNative{done: make(chan struct{})}, nil
	}}
	subject := adapter.Subject{Namespace: Namespace, Value: uuid.NewString()}
	events, err := a.Start(context.Background(), adapter.Launch{Subject: subject, Folder: project, Template: map[string]json.RawMessage{}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), subject)
	opts.Idle("req-1", "unreadable")
	opts.Limited(claude.LimitedTurn{RequestID: "req-2", TraceNote: "shorter"})
	failure := errors.New("native failure")
	opts.Failed(failure, "req-3", "unreadable")
	for _, want := range []adapter.Event{{Kind: adapter.Idle, RequestID: "req-1", TraceNote: "unreadable"}, {Kind: adapter.Limited, RequestID: "req-2", TraceNote: "shorter"}, {Kind: adapter.Error, RequestID: "req-3", TraceNote: "unreadable", Err: failure}} {
		select {
		case got := <-events:
			if got.Kind != want.Kind || got.RequestID != want.RequestID || got.TraceNote != want.TraceNote || got.Err != want.Err {
				t.Fatalf("event = %+v, want %+v", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no event")
		}
	}
}

func (*fakeNative) Commands(context.Context) ([]adapter.AppCommand, error) { return nil, nil }
