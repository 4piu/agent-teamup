// Package antigravityadapter implements the worker seam for Antigravity's
// `agy acp` on the shared ACP controller (host.md §29).
package antigravityadapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

const (
	AdapterID        = "antigravity-acp"
	SubjectNamespace = "antigravity"

	// maximumTurnTrace bounds the frames kept for one refused turn (host.md §9):
	// the oldest are dropped first.
	maximumTurnTrace = 256 << 10
)

// Texts (host.md §29).
const (
	textNotRunning    = "Antigravity is not running."
	textBusy          = "Antigravity is busy."
	textNoTask        = "The worker has no task running."
	textModeMissing   = "Antigravity doesn't offer the auto mode Teamup needs."
	textHistory       = "Teamup can't show Antigravity conversations yet."
	noteAllowed       = "Antigravity asked to run a tool; Teamup allowed it once."
	noteCancelled     = "Antigravity asked to run a tool without an allow-once choice; Teamup cancelled it."
	noteUsageUnread   = "Antigravity's usage couldn't be read."
	noteUsageFailTurn = "Antigravity's usage couldn't be read; the turn's end was judged from its answer alone."
)

// Native is the part of the shared ACP controller the adapter uses.
type Native interface {
	Initialize(context.Context) (acp.Capabilities, error)
	NewSession(context.Context, string, []acp.MCPServer) (acp.Session, error)
	LoadSessionStdio(context.Context, string, string, []acp.StdioMCPServer) (acp.Session, error)
	ListSessionCatalog(context.Context, string) ([]acp.SessionInfo, error)
	SetModel(context.Context, string, string) error
	SetMode(context.Context, string, string) error
	StartPrompt(context.Context, string, string, acp.PromptOptions) (*acp.PromptTask, error)
	Cancel(context.Context, string) (acp.PromptResult, error)
	Close(context.Context) error
	Done() <-chan struct{}
}

type Launcher func(context.Context, acp.LaunchOptions) (Native, error)

type Adapter struct {
	Executable, Project string
	// MaxCandidates is the current max_candidates setting; 0 means the default.
	MaxCandidates int
	// Launch and Run replace the controller launch and the `agy` commands in tests.
	Launch Launcher
	Run    Runner
	// TraceNote writes one delivery-trace note (S-4); requestID is the landing
	// whose turn is running, or "" outside a turn. Nil writes nothing.
	TraceNote func(requestID, note string)
	// UsageBound, when positive, replaces the usage read's bound (tests).
	UsageBound time.Duration

	mu                      sync.Mutex
	native                  Native
	subject                 adapter.Subject
	model                   string
	busy                    bool
	events                  <-chan adapter.Event
	publish                 func(adapter.Event)
	cancel                  context.CancelFunc
	observerDone, relayDone <-chan struct{}
	poller                  *usagepoll.Poller
	skipped                 *skipLog
	turns                   sync.WaitGroup
	frames                  *turnFrames

	mu2       sync.Mutex // guards UsageBound
	requestMu sync.Mutex
	requestID string
}

var _ adapter.Adapter = (*Adapter)(nil)

func (a *Adapter) ID() string { return AdapterID }

func (a *Adapter) AppVersion(ctx context.Context) string {
	return adapter.ReadAppVersion(ctx, a.binary(), a.Project)
}

func (a *Adapter) Static() adapter.Capabilities {
	return adapter.Capabilities{RemoveOptions: []string{"keep", "delete"}, AbortTurn: true, ChangeModel: true}
}

func userAction(text string) error {
	return &adapter.UserActionError{Text: text, Err: errors.New(text)}
}

func (a *Adapter) note(note string) {
	if a.TraceNote == nil {
		return
	}
	a.requestMu.Lock()
	id := a.requestID
	a.requestMu.Unlock()
	a.TraceNote(id, note)
}

func (a *Adapter) setRequest(id string) {
	a.requestMu.Lock()
	a.requestID = id
	a.requestMu.Unlock()
}

// permissionAnswer is AG-8: the first offered allow_once option, else cancelled.
func (a *Adapter) permissionAnswer(params json.RawMessage) string {
	var request struct {
		Options []struct {
			ID   string `json:"optionId"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(params, &request)
	for _, option := range request.Options {
		if option.Kind == "allow_once" && option.ID != "" {
			a.note(noteAllowed)
			return option.ID
		}
	}
	a.note(noteCancelled)
	return ""
}

func (a *Adapter) launch(ctx context.Context, folder string, update func(json.RawMessage)) (Native, error) {
	binary := a.binary()
	if !strings.Contains(binary, "/") {
		var err error
		if binary, err = exec.LookPath(binary); err != nil {
			return nil, err
		}
	}
	var env []string
	for _, v := range os.Environ() {
		if k, _, _ := strings.Cut(v, "="); !strings.HasPrefix(k, "TEAMUP_MANAGED_") {
			env = append(env, v)
		}
	}
	options := acp.LaunchOptions{Executable: binary, Args: []string{"acp"}, Directory: folder, Environment: env, Update: update, PermissionAnswer: a.permissionAnswer}
	if a.Launch != nil {
		return a.Launch(ctx, options)
	}
	return acp.Launch(ctx, options)
}

// temporary runs fn on a short-lived, initialized ACP process in folder.
func (a *Adapter) temporary(ctx context.Context, folder string, fn func(Native) error) error {
	n, err := a.launch(ctx, folder, nil)
	if err != nil {
		return err
	}
	defer n.Close(context.Background())
	if _, err = n.Initialize(ctx); err != nil {
		return err
	}
	return fn(n)
}

func (a *Adapter) Capabilities(ctx context.Context) (adapter.Capabilities, error) {
	ids, err := a.readModels(ctx)
	if err != nil {
		return adapter.Capabilities{}, err
	}
	var candidates []adapter.Candidate
	if err = a.temporary(ctx, a.Project, func(n Native) (err error) {
		candidates, err = a.candidates(ctx, n)
		return err
	}); err != nil {
		return adapter.Capabilities{}, err
	}
	c := a.Static()
	for _, id := range ids {
		c.Models = append(c.Models, adapter.ModelChoice{Model: id, Efforts: []string{}})
	}
	c.Candidates = candidates
	return c, nil
}

// candidates is AG-4: the project's own rows of the one-answer list, newest first.
func (a *Adapter) candidates(ctx context.Context, n Native) ([]adapter.Candidate, error) {
	rows, err := n.ListSessionCatalog(ctx, a.Project)
	if err != nil {
		return nil, err
	}
	type dated struct {
		info acp.SessionInfo
		at   time.Time
		ok   bool
	}
	var parsed, unparsed []dated
	for _, row := range rows {
		if row.CWD != a.Project {
			continue
		}
		at, perr := time.Parse(time.RFC3339, row.UpdatedAt)
		if perr != nil {
			unparsed = append(unparsed, dated{info: row})
			continue
		}
		parsed = append(parsed, dated{row, at, true})
	}
	sort.SliceStable(parsed, func(i, j int) bool { return parsed[i].at.After(parsed[j].at) })
	limit := adapter.CandidateLimit(a.MaxCandidates)
	out := []adapter.Candidate{}
	for _, d := range append(parsed, unparsed...) {
		if len(out) == limit {
			break
		}
		out = append(out, adapter.Candidate{Conversation: d.info.ID, Title: d.info.Title, Folder: d.info.CWD})
	}
	return out, nil
}

func (a *Adapter) Candidates(ctx context.Context) ([]adapter.Candidate, error) {
	var out []adapter.Candidate
	err := a.temporary(ctx, a.Project, func(n Native) (err error) {
		out, err = a.candidates(ctx, n)
		return err
	})
	return out, err
}

// Create is AG-5: a session made and given its model, with no prompt sent.
func (a *Adapter) Create(ctx context.Context, folder string, _ map[string]json.RawMessage, model string, effort adapter.Effort) (adapter.Subject, error) {
	if effort != nil {
		return adapter.Subject{}, adapter.ErrUnsupported
	}
	var id string
	err := a.temporary(ctx, folder, func(n Native) error {
		session, err := n.NewSession(ctx, folder, nil)
		if err != nil {
			return err
		}
		id = session.ID
		if model == "" {
			return nil
		}
		if err = n.SetModel(ctx, id, model); err != nil {
			if e, ok := acp.AsControllerError(err); ok && e.Kind == acp.ErrorRemote && e.Code == -32602 {
				return userAction(fmt.Sprintf("Antigravity doesn't offer the model %s.", model))
			}
			return err
		}
		return nil
	})
	if err != nil {
		if id != "" {
			// The process is closed; the half-made conversation goes with it.
			if cleanErr := a.clean(context.Background(), id); cleanErr != nil {
				log.Printf("Antigravity conversation %s wasn't deleted after a failed create: %v", id, cleanErr)
			}
		}
		return adapter.Subject{}, err
	}
	return adapter.Subject{Namespace: SubjectNamespace, Value: id}, nil
}

func (a *Adapter) Adopt(ctx context.Context, id string) (adapter.Subject, string, error) {
	cs, err := a.Candidates(ctx)
	if err != nil {
		return adapter.Subject{}, "", err
	}
	for _, c := range cs {
		if c.Conversation == id {
			return adapter.Subject{Namespace: SubjectNamespace, Value: id}, c.Folder, nil
		}
	}
	return adapter.Subject{}, "", userAction(fmt.Sprintf("The conversation %s can't be opened.", id))
}

func (a *Adapter) History(context.Context, adapter.Subject, string, adapter.HistoryQuery) (adapter.HistoryPage, error) {
	return adapter.HistoryPage{}, userAction(textHistory)
}

func (*Adapter) Compact(context.Context, adapter.Subject) error { return adapter.ErrUnsupported }
func (*Adapter) ArchiveSession(context.Context, adapter.Subject) error {
	return adapter.ErrUnsupported
}

// DeleteSession is AG-17; the worker's process is already stopped.
func (a *Adapter) DeleteSession(ctx context.Context, s adapter.Subject) error {
	return a.clean(ctx, s.Value)
}

// Classify is AG-16.
func (*Adapter) Classify(err error) adapter.Class {
	var command *CommandError
	if errors.As(err, &command) && command.Command == "models" && command.ExitCode == 1 && strings.Contains(command.Stderr, "Please sign in") {
		return adapter.AuthRequired
	}
	if e, ok := acp.AsControllerError(err); ok && e.Kind == acp.ErrorRemote {
		switch {
		case e.Code == -32000 && e.Message == "Authentication required":
			return adapter.AuthRequired
		case e.Code == -32002 && strings.HasPrefix(e.Message, "Session not found"):
			return adapter.ConversationUnavailable
		}
	}
	return adapter.Recoverable
}
