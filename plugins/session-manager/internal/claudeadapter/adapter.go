// Package claudeadapter implements the Claude Code worker adapter.
// One instance belongs to one
// worker actor; the capability probe has its own short-lived controller.
package claudeadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history/claudehistory"
	"github.com/google/uuid"
)

const Namespace = "claude-code-session-v1"

var ErrConversationUnavailable = errors.New("The conversation can't be opened. Clear it to start a new one, or remove the worker.")

type Native interface {
	Commands(context.Context) ([]adapter.AppCommand, error)
	ListModels(context.Context) ([]claude.ModelOption, error)
	GetAppliedSettings(context.Context) (claude.AppliedSettings, error)
	ApplyModelSettings(context.Context, string, *string) (claude.AppliedSettings, error)
	Land(context.Context, string, string) error
	AbortTurn(context.Context) error
	Close(context.Context) error
	Done() <-chan struct{}
}
type Launcher func(context.Context, claude.LaunchOptions) (Native, error)
type Adapter struct {
	Executable, ConfigDir, Project string
	// MaxCandidates is the current max_candidates setting; 0 means the default.
	MaxCandidates int
	Launch        Launcher
	// CandidateCache is shared by the host factory across short-lived probes
	// and worker adapters. Native worker state remains per adapter.
	CandidateCache *CandidateCache
	candidateCache CandidateCache
	native         Native
	subject        adapter.Subject
	events         <-chan adapter.Event
	eventsDone     <-chan struct{}
	cancel         context.CancelFunc
}

// CandidateCache retains transcript metadata for one host lifetime. Its zero
// value is ready to use. Standalone adapters use their own private cache.
type CandidateCache struct {
	mu      sync.Mutex
	entries map[string]candidateSummary
}

type candidateSummary struct {
	size          int64
	modified      time.Time
	title, folder string
}

var _ adapter.Adapter = (*Adapter)(nil)

func (a *Adapter) ID() string { return claude.AdapterID }

func (a *Adapter) AppVersion(ctx context.Context) string {
	binary := a.Executable
	if binary == "" {
		binary = "claude"
	}
	return adapter.ReadAppVersion(ctx, binary, a.Project)
}

func (a *Adapter) launch(ctx context.Context, o claude.LaunchOptions) (Native, error) {
	if a.Launch != nil {
		return a.Launch(ctx, o)
	}
	return claude.Launch(ctx, o)
}
func streamArgs() []string {
	return []string{"--print", "--verbose", "--input-format", "stream-json", "--output-format", "stream-json"}
}
func (a *Adapter) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	n, err := a.launch(ctx, claude.LaunchOptions{Executable: a.Executable, Directory: a.Project, Args: streamArgs(), CloseGrace: 5 * time.Second})
	if err != nil {
		return adapter.Capabilities{}, err
	}
	defer n.Close(context.Background())
	models, err := n.ListModels(ctx)
	if err != nil {
		return adapter.Capabilities{}, err
	}
	settings, err := n.GetAppliedSettings(ctx)
	if err != nil {
		return adapter.Capabilities{}, err
	}
	candidates, err := a.candidates(ctx)
	if err != nil {
		return adapter.Capabilities{}, err
	}
	result := adapter.Capabilities{ChangeModel: true, AbortTurn: true, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}, Models: []adapter.ModelChoice{}, DefaultModel: settings.Model, DefaultEffort: settings.Effort, RemoveOptions: []string{"keep", "delete"}, Candidates: candidates}
	for _, m := range models {
		efforts := append([]string{}, m.Efforts...)
		result.Models = append(result.Models, adapter.ModelChoice{Model: m.Value, Efforts: efforts})
	}
	if err = n.Close(ctx); err != nil {
		return adapter.Capabilities{}, err
	}
	if err = ctx.Err(); err != nil {
		return adapter.Capabilities{}, err
	}
	return result, nil
}
func (a *Adapter) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: []string{"keep", "delete"}, ChangeModel: true, AbortTurn: true, Autocompact: &adapter.AutocompactRange{Min: 100000, Max: 1000000}}
}
func (a *Adapter) Candidates(ctx context.Context) ([]adapter.Candidate, error) {
	return a.candidates(ctx)
}
func (a *Adapter) candidates(ctx context.Context) ([]adapter.Candidate, error) {
	cache := a.CandidateCache
	if cache == nil {
		cache = &a.candidateCache
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	files, err := filepath.Glob(filepath.Join(a.ConfigDir, "projects", "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	type item struct {
		path     string
		size     int64
		modified time.Time
	}
	list := make([]item, 0, len(files))
	for _, p := range files {
		info, e := os.Stat(p)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if info.Mode().IsRegular() {
			list = append(list, item{path: p, size: info.Size(), modified: info.ModTime()})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].modified.Equal(list[j].modified) {
			return list[i].path < list[j].path
		}
		return list[i].modified.After(list[j].modified)
	})
	limit := adapter.CandidateLimit(a.MaxCandidates)
	nextCache := make(map[string]candidateSummary, limit)
	result := []adapter.Candidate{}
	for _, p := range list {
		if len(result) == limit {
			break
		}
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		id := strings.TrimSuffix(filepath.Base(p.path), ".jsonl")
		parsed, e := uuid.Parse(id)
		if e != nil || parsed.String() != id {
			continue
		}
		cached, hit := cache.entries[p.path]
		if !hit || cached.size != p.size || !cached.modified.Equal(p.modified) {
			title, folder, e := claudehistory.Summary(ctx, p.path)
			if e != nil {
				return nil, e
			}
			cached = candidateSummary{size: p.size, modified: p.modified, title: title, folder: folder}
		}
		nextCache[p.path] = cached
		title, folder := cached.title, cached.folder
		if !filepath.IsAbs(folder) {
			continue
		}
		result = append(result, adapter.Candidate{Conversation: id, Title: title, Folder: folder})
	}
	cache.entries = nextCache
	return result, nil
}
func (a *Adapter) Create(ctx context.Context, _ string, _ map[string]json.RawMessage, _ string, _ adapter.Effort) (adapter.Subject, error) {
	if err := ctx.Err(); err != nil {
		return adapter.Subject{}, err
	}
	id, err := uuid.NewRandom()
	return adapter.Subject{Namespace: Namespace, Value: id.String()}, err
}
func (a *Adapter) Adopt(ctx context.Context, id string) (adapter.Subject, string, error) {
	candidates, err := a.candidates(ctx)
	if err != nil {
		return adapter.Subject{}, "", err
	}
	for _, c := range candidates {
		if c.Conversation == id {
			exists, e := a.transcript(adapter.Subject{Namespace: Namespace, Value: id}, c.Folder)
			if e != nil {
				return adapter.Subject{}, "", e
			}
			if !exists {
				return adapter.Subject{}, "", ErrConversationUnavailable
			}
			return adapter.Subject{Namespace: Namespace, Value: id}, c.Folder, nil
		}
	}
	return adapter.Subject{}, "", ErrConversationUnavailable
}

// transcriptPath is the transcript file of a conversation, as transcript
// checks it.
func (a *Adapter) transcriptPath(id, folder string) string {
	return filepath.Join(a.ConfigDir, "projects", folderSlug(folder), id+".jsonl")
}

func folderSlug(folder string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, folder)
}

func (a *Adapter) transcript(s adapter.Subject, folder string) (bool, error) {
	id, e := uuid.Parse(s.Value)
	if e != nil || id.String() != s.Value || s.Namespace != Namespace {
		return false, ErrConversationUnavailable
	}
	slug := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, folder)
	_, e = os.Stat(filepath.Join(a.ConfigDir, "projects", slug, s.Value+".jsonl"))
	if errors.Is(e, os.ErrNotExist) {
		return false, nil
	}
	return e == nil, e
}
func (a *Adapter) Start(ctx context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	if err := adapter.CheckAppProgram("Claude Code", a.Executable, "claude"); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.native != nil {
		select {
		case <-a.native.Done():
			if err := a.Stop(ctx, a.subject); err != nil {
				return nil, err
			}
		default:
			return nil, errors.New("Claude process is already running")
		}
	}
	exists, err := a.transcript(l.Subject, l.Folder)
	if err != nil {
		return nil, err
	}
	args := streamArgs()
	if l.Model != "" {
		args = append(args, "--model", l.Model)
	}
	if l.Model != "" && l.Effort != nil {
		args = append(args, "--effort", *l.Effort)
	}
	var approval, instructions string
	if raw := l.Template["approval_policy"]; len(raw) > 0 {
		if err = json.Unmarshal(raw, &approval); err != nil {
			return nil, err
		}
	}
	if approval != "" && approval != "never" {
		return nil, errors.New("managed approval_policy must be never")
	}
	if raw := l.Template["base_instructions"]; len(raw) > 0 {
		if err = json.Unmarshal(raw, &instructions); err != nil {
			return nil, err
		}
	}
	args = append(args, "--permission-mode", "bypassPermissions", "--allow-dangerously-skip-permissions")
	if instructions != "" {
		args = append(args, "--append-system-prompt", instructions)
	}
	// Managed workers always use the project's installed core, even when the
	// conversation folder has no connector installation of its own.
	program, err := adapter.ManagedConnectorProgram(a.Project)
	if err != nil {
		return nil, err
	}
	mcpConfig, err := json.Marshal(struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}{Servers: map[string]struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}{"teamup": {Command: program, Args: []string{"connector", "claude", "mcp", "--managed", "--project", a.Project}}}})
	if err != nil {
		return nil, err
	}
	if l.Autocompact != nil {
		args = append(args, "--autocompact", strconv.FormatInt(*l.Autocompact, 10))
	}
	args = append(args, "--mcp-config", string(mcpConfig), "--allowedTools", "mcp__teamup__*")
	mode := "--session-id"
	if exists {
		mode = "--resume"
	}
	args = append(args, mode, l.Subject.Value)
	lifetime, cancel := context.WithCancel(context.Background())
	events, publish, eventsDone := nativeEvents(lifetime)
	observe := func(kind string, err error) {
		k, ok := map[string]adapter.EventKind{"busy": adapter.Busy, "idle": adapter.Idle, "error": adapter.Error, "exited": adapter.Exited}[kind]
		if !ok {
			return
		}
		if k == adapter.Exited {
			err = adapter.AppExitOf(err)
		}
		publish(adapter.Event{Kind: k, Err: err})
	}
	usage := &usageWindows{}
	activity := &conversation.ActivityObserver{App: "claude"}
	contextFrame, startupContext := contextObservations(publish)
	backgroundCount := 0
	frame := func(raw json.RawMessage) {
		contextFrame(raw)
		var frame struct {
			Type    string            `json:"type"`
			Subtype string            `json:"subtype"`
			Tasks   []json.RawMessage `json:"tasks"`
		}
		if json.Unmarshal(raw, &frame) == nil && frame.Type == "system" && frame.Subtype == "background_tasks_changed" && frame.Tasks != nil {
			if count := len(frame.Tasks); count != backgroundCount {
				backgroundCount = count
				publish(adapter.Event{Kind: adapter.BackgroundTasks, BackgroundTasks: count})
			}
		}
		if text, ok := activity.Observe(raw); ok {
			publish(adapter.Event{Kind: adapter.Activity, Activity: &text})
		}
	}
	n, err := a.launch(ctx, claude.LaunchOptions{Executable: a.Executable, Directory: l.Folder, Args: args, Environment: l.Env, ExpectedSessionID: l.Subject.Value, CloseGrace: 5 * time.Second, Managed: true, Observe: observe, Frame: frame, Limited: func(t claude.LimitedTurn) {
		publish(adapter.Event{Kind: adapter.Limited, RequestID: t.RequestID, ResetAt: t.ResetAt, RawFrames: t.Frames, TraceNote: t.TraceNote})
	}, StartupContext: startupContext, UsageFailure: l.UsageFailure, Usage: func(ws []claude.UsageWindow) {
		usage.publish(ws, publish)
	}, Transcript: func(id string) string { return a.transcriptPath(id, l.Folder) }, Failed: func(err error, id, note string) {
		publish(adapter.Event{Kind: adapter.Error, Err: err, RequestID: id, TraceNote: note})
	}, Idle: func(id, note string) { publish(adapter.Event{Kind: adapter.Idle, RequestID: id, TraceNote: note}) }, Taken: func(id string) { publish(adapter.Event{Kind: adapter.Taken, RequestID: id}) }})
	if err != nil {
		cancel()
		<-eventsDone
		var unreadable *claude.TranscriptUnreadableError
		if errors.As(err, &unreadable) {
			log.Printf("Claude Code start refused: %v", err)
			err = &adapter.UserActionError{Text: "Claude Code's conversation file couldn't be read. The details are in the host's log.", Err: err}
		}
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		cancel()
		_ = n.Close(context.Background())
		<-eventsDone
		return nil, err
	}
	a.native, a.subject, a.events, a.cancel, a.eventsDone = n, l.Subject, events, cancel, eventsDone
	l.ReportOwnedProcess(n)
	return events, nil
}
func (a *Adapter) Attach(ctx context.Context, l adapter.Launch) (<-chan adapter.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.native == nil || a.subject != l.Subject {
		return nil, errors.New("Claude process is not owned by this host")
	}
	select {
	case <-a.native.Done():
		return nil, errors.New("Claude process has exited")
	default:
		return a.events, nil
	}
}
func (a *Adapter) Stop(ctx context.Context, s adapter.Subject) error {
	if a.native == nil {
		return nil
	}
	if a.subject != s {
		return errors.New("Claude subject differs from the owned process")
	}
	a.cancel()
	<-a.eventsDone
	err := a.native.Close(ctx)
	select {
	case <-a.native.Done():
		a.native = nil
		a.events = nil
		a.cancel = nil
		return nil
	default:
		if err == nil {
			err = errors.New("Claude process did not close")
		}
		return err
	}
}
func (a *Adapter) SetModel(ctx context.Context, s adapter.Subject, model string, effort *string) error {
	if a.native == nil || a.subject != s {
		return errors.New("Claude process is not running")
	}
	_, err := a.native.ApplyModelSettings(ctx, model, effort)
	return err
}
func (a *Adapter) ReadModel(ctx context.Context, s adapter.Subject) (string, *string, error) {
	if a.native == nil || a.subject != s {
		return "", nil, errors.New("Claude process is not running")
	}
	settings, err := a.native.GetAppliedSettings(ctx)
	if err != nil {
		return "", nil, err
	}
	if settings.Model == nil {
		return "", nil, errors.New("Claude did not report a model")
	}
	return *settings.Model, settings.Effort, nil
}
func (a *Adapter) Land(ctx context.Context, id, prompt string) error {
	if a.native == nil {
		return errors.New("Claude process is not running")
	}
	return a.native.Land(ctx, id, prompt)
}
func (*Adapter) ArchiveSession(context.Context, adapter.Subject) error { return adapter.ErrUnsupported }
func (a *Adapter) AbortTurn(ctx context.Context, s adapter.Subject) error {
	if a.native == nil || a.subject != s {
		return errors.New("Claude process is not running")
	}
	err := a.native.AbortTurn(ctx)
	if err == nil {
		return nil
	}
	var native *claude.ControllerError
	text := "Claude Code didn't confirm that the task stopped."
	if errors.As(err, &native) && native.Kind != claude.ErrorTimeout {
		text = fmt.Sprintf("Claude Code didn't stop the task: %s.", native.Message)
	}
	return &adapter.UserActionError{Text: text, Err: err}
}
func (*Adapter) Compact(context.Context, adapter.Subject) error { return adapter.ErrUnsupported }

func (*Adapter) Classify(err error) adapter.Class {
	var script *adapter.ScriptProgramError
	if errors.As(err, &script) {
		return adapter.SetupRequired
	}
	if errors.Is(err, ErrConversationUnavailable) {
		return adapter.ConversationUnavailable
	}
	var native *claude.NativeFailure
	if errors.As(err, &native) {
		if native.AuthenticationFailed() {
			return adapter.AuthRequired
		}
		if native.ConversationUnavailable() {
			return adapter.ConversationUnavailable
		}
	}
	return adapter.Recoverable
}
