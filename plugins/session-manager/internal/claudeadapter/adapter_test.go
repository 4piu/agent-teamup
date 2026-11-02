package claudeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/google/uuid"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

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
	a := &Adapter{Executable: "/fake/claude", Project: dir, ConfigDir: config, Launch: func(ctx context.Context, o claude.LaunchOptions) (Native, error) {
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
	l := adapter.Launch{Subject: s, Folder: dir, Model: "model-a", Effort: text("high"), Template: map[string]json.RawMessage{"approval_policy": json.RawMessage(`"never"`), "base_instructions": json.RawMessage(`"Keep evidence."`), "sandbox": json.RawMessage(`"read-only"`)}, Env: []string{"TEAMUP_MANAGED_NONCE=fresh"}}
	if _, err = a.Attach(context.Background(), l); err == nil {
		t.Fatal("adopted a foreign process")
	}
	events, err := a.Start(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), s)
	args := append(streamArgs(), "--model", "model-a", "--effort", "high", "--permission-mode", "bypassPermissions", "--allow-dangerously-skip-permissions", "--append-system-prompt", "Keep evidence.", "--mcp-config", `{"mcpServers":{"teamup":{"command":"`+filepath.Join(dir, ".teamup", "programs", "core", "teamup-core")+`","args":["connector","claude","mcp","--managed"]}}}`, "--strict-mcp-config", "--allowedTools", "mcp__teamup__*", "--session-id", s.Value)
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
	for _, call := range []func(context.Context, adapter.Subject) error{a.DeleteSession, a.ArchiveSession, a.Compact, a.AbortTurn} {
		if !errors.Is(call(context.Background(), s), adapter.ErrUnsupported) {
			t.Fatal("unsupported operation had an effect")
		}
	}
}

func TestCapabilityProbeAndCandidateEvidence(t *testing.T) {
	dir := t.TempDir()
	config := t.TempDir()
	folder := filepath.Join(config, "projects", "-project")
	os.MkdirAll(folder, 0700)
	id := uuid.NewString()
	raw, _ := json.Marshal(map[string]any{"type": "user", "cwd": "/project", "message": map[string]any{"role": "user", "content": strings.Repeat("é", 140)}})
	os.WriteFile(filepath.Join(folder, id+".jsonl"), append(raw, '\n'), 0600)
	n := &fakeNative{done: make(chan struct{}), models: []claude.ModelOption{{Value: "model", Efforts: []string{"low", "high"}}}, settings: claude.AppliedSettings{Model: text("model"), Effort: text("high")}}
	a := &Adapter{Executable: "claude", Project: dir, ConfigDir: config, Launch: func(ctx context.Context, o claude.LaunchOptions) (Native, error) {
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
	if !reflect.DeepEqual(n.calls, []string{"list_models", "get_settings", "close"}) || !reflect.DeepEqual(caps.RemoveOptions, []string{"keep"}) || caps.Compact || caps.AbortTurn || len(caps.Candidates) != 1 || len(caps.Candidates[0].Title) != 256 || caps.Candidates[0].Folder != "/project" {
		t.Fatal(n.calls, caps)
	}
	s, got, err := a.Adopt(context.Background(), id)
	if err != nil || s.Namespace != Namespace || s.Value != id || got != "/project" {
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
		if err := os.WriteFile(file, []byte(`{"type":"user","cwd":"/project","message":{"role":"user","content":"Hello"}}`+"\n"), 0600); err != nil {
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
