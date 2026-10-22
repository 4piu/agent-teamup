package manager

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history/claudehistory"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history/codexhistory"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history/copilothistory"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history/opencodehist"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// HistoryLocations names where the harnesses keep history files the manager
// reads directly. Both are the directories the manager launched the harness
// with.
type HistoryLocations struct {
	ClaudeConfigDir func() string
	CopilotHome     func() string
}

// HistoryReaders returns the four native-history readers by adapter ID. Codex
// and OpenCode are read through the worker's live server only: the manager
// never starts a server to read.
func (manager *NativeManager) HistoryReaders(locations HistoryLocations) map[string]history.Reader {
	return map[string]history.Reader{
		claude.AdapterID:          claudehistory.New(locations.ClaudeConfigDir),
		acp.AdapterID:             copilothistory.New(locations.CopilotHome),
		codex.AdapterID:           codexhistory.New(manager.codexHistorySource),
		managedopencode.AdapterID: opencodehist.New(manager.openCodeHistorySource),
	}
}

func (manager *NativeManager) codexHistorySource(bindingID string) (codexhistory.Source, bool) {
	control := manager.currentControl(bindingID)
	if control == nil {
		return nil, false
	}
	source, ok := control.controller.(codexhistory.Source)
	return source, ok
}

func (manager *NativeManager) openCodeHistorySource(bindingID string) (opencodehist.Source, bool) {
	manager.mu.Lock()
	control := manager.openCodeControls[bindingID]
	manager.mu.Unlock()
	if control == nil || channelClosed(control.controller.Done()) {
		return nil, false
	}
	source, ok := control.controller.(opencodehist.Source)
	return source, ok
}

// NewConversationService builds the read operations over the turn log and the
// native histories.
func (manager *NativeManager) NewConversationService(readers map[string]history.Reader) *conversation.Service {
	return &conversation.Service{Store: manager.store, Readers: readers}
}

// UseHistoryReaders also lets a restart, and every later acquire of a Codex or
// OpenCode worker, settle open turn records by looking their native key up in
// the history.
func (manager *NativeManager) UseHistoryReaders(readers map[string]history.Reader) {
	finders := map[string]turnlog.Finder{}
	for adapter, reader := range readers {
		finders[adapter] = readerFinder{manager: manager, adapter: adapter, reader: reader}
	}
	// OpenCode alone answers a repeated message ID with the original item, so it
	// alone may be sent a message again without asking the author.
	manager.SetTurnReaders(turnlog.Reconciliation{Finders: finders,
		Resenders: map[string]turnlog.Resender{managedopencode.AdapterID: openCodeResender{manager: manager}}})
}

// readerFinder answers a turn record's native-key lookup from a history
// reader. It reports "cannot tell" (an error) for anything the reader could
// not read, so nothing is settled on a guess.
type readerFinder struct {
	manager *NativeManager
	adapter string
	reader  history.Reader
}

func (finder readerFinder) Find(ctx context.Context, turn turnlog.Turn) (turnlog.Finding, error) {
	key := firstNonEmpty(turn.NativeKey, turn.NativeInputID, turn.DirectMessageID, turn.OnboardingCorrelation)
	if key == "" {
		return turnlog.Finding{}, history.UnavailableError{Unavailable: history.Unavailable{Code: history.ReadFailed, Summary: "the record has no native key"}}
	}
	found, err := finder.reader.Find(ctx, finder.target(turn), key, finder.since(turn))
	if err != nil {
		return turnlog.Finding{}, err
	}
	return finder.finding(ctx, turn, found)
}

func (finder readerFinder) target(turn turnlog.Turn) history.Target {
	return history.Target{BindingID: turn.BindingID, AdapterID: finder.adapter, NativeSessionID: turn.NativeSessionID}
}

func (finder readerFinder) since(turn turnlog.Turn) time.Time {
	if turn.SubmittedAt != nil {
		return turn.SubmittedAt.Add(-time.Minute)
	}
	return time.Time{}
}

// FindMany looks several records of one native session up in one scan of its history, when the reader can; otherwise it
// asks about each in turn. Records without a native key are answered with an error, as Find does.
func (finder readerFinder) FindMany(ctx context.Context, turns []turnlog.Turn) (map[string]turnlog.FindResult, error) {
	out := make(map[string]turnlog.FindResult, len(turns))
	many, ok := finder.reader.(history.ManyFinder)
	if !ok || len(turns) == 0 {
		for _, turn := range turns {
			found, err := finder.Find(ctx, turn)
			out[turn.TurnID] = turnlog.FindResult{Finding: found, Err: err}
		}
		return out, nil
	}
	var keys []string
	keyOf := map[string]string{}
	var since time.Time
	unbounded := false
	for _, turn := range turns {
		key := firstNonEmpty(turn.NativeKey, turn.NativeInputID, turn.DirectMessageID, turn.OnboardingCorrelation)
		if key == "" {
			out[turn.TurnID] = turnlog.FindResult{Err: history.UnavailableError{Unavailable: history.Unavailable{Code: history.ReadFailed, Summary: "the record has no native key"}}}
			continue
		}
		keyOf[turn.TurnID] = key
		keys = append(keys, key)
		// The oldest bound covers every record; a record with no submit time scans the whole history.
		if bound := finder.since(turn); bound.IsZero() {
			unbounded = true
		} else if since.IsZero() || bound.Before(since) {
			since = bound
		}
	}
	if unbounded {
		since = time.Time{}
	}
	if len(keys) == 0 {
		return out, nil
	}
	found, err := many.FindMany(ctx, finder.target(turns[0]), keys, since)
	if err != nil {
		return nil, err
	}
	for _, turn := range turns {
		key, ok := keyOf[turn.TurnID]
		if !ok {
			continue
		}
		result, err := finder.finding(ctx, turn, found[key])
		out[turn.TurnID] = turnlog.FindResult{Finding: result, Err: err}
	}
	return out, nil
}

// finding turns a reader's answer into the turn log's.
func (finder readerFinder) finding(ctx context.Context, turn turnlog.Turn, found history.Finding) (turnlog.Finding, error) {
	if found.Unavailable != nil {
		return turnlog.Finding{}, history.UnavailableError{Unavailable: *found.Unavailable}
	}
	result := turnlog.Finding{Found: found.Found, NativeTurnID: found.NativeTurnID, AbsorbedInto: found.AbsorbedInto, Session: turnlog.SessionPresent}
	switch {
	case found.Found && found.Ended:
		if terminal, ok := terminalFromHistory(finder.adapter, found); ok {
			result.Terminal = &terminal
		}
	case !found.Found && found.Gone:
		result.Session = turnlog.SessionGone
	case !found.Found:
		// The key is absent from the session that was recorded. If the worker
		// has since moved to another native session, that session was replaced.
		ctx, cancel := persistenceContext(ctx)
		binding, getErr := finder.manager.store.Get(ctx, turn.BindingID)
		cancel()
		if getErr == nil && binding.NativeLocator != turn.NativeSessionID {
			result.Session = turnlog.SessionReplaced
		}
	}
	return result, nil
}

// terminalFromHistory maps the end a history keeps. Claude and Copilot keep
// none, so a turn found there stays open until the live capture or a lost
// connection settles it.
func terminalFromHistory(adapter string, found history.Finding) (turnlog.Terminal, bool) {
	at := time.Now()
	if found.EndedAt != nil {
		at = *found.EndedAt
	}
	if found.NativeTerminal == "" {
		// Claude and Copilot keep no end value. When their history shows the turn
		// finished and the live capture was missed, the record is settled as
		// unmapped, with the evidence named: never as completed, which would be
		// a claim the history does not make.
		if adapter == claude.AdapterID || adapter == acp.AdapterID {
			return turnlog.Terminal{Disposition: turnlog.Unmapped, NativeTerminal: "ended_in_history", At: at,
				Error: "the native history shows the turn ended, but it keeps no terminal value and the live one was not captured"}, true
		}
		return turnlog.Terminal{}, false
	}
	switch adapter {
	case codex.AdapterID:
		status, kind, _ := strings.Cut(found.NativeTerminal, "/")
		disposition, native := turnlog.FromCodex(status, kind)
		return turnlog.Terminal{Disposition: disposition, NativeTerminal: native, At: at}, true
	case managedopencode.AdapterID:
		outcome, _, _ := strings.Cut(found.NativeTerminal, "/")
		disposition, native := turnlog.FromOpenCode(outcome)
		return turnlog.Terminal{Disposition: disposition, NativeTerminal: found.NativeTerminal, At: at}, native != ""
	}
	return turnlog.Terminal{}, false
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// settleTurnLogAfterAcquire looks open records up again once a Codex or OpenCode
// worker is live: their histories can be read only then.
func (manager *NativeManager) settleTurnLogAfterAcquire() {
	// Tracked: shutdown cancels it and waits for it, and after shutdown none starts.
	manager.settles.start(func(parent context.Context) {
		ctx, cancel := context.WithTimeout(parent, persistenceTimeout)
		defer cancel()
		_ = manager.reconcileTurnLog(ctx)
	})
}

// openCodeResender sends a message OpenCode may not have received again, under
// the same message ID: if it was received, the server returns the original item
// and runs nothing twice.
type openCodeResender struct{ manager *NativeManager }

func (resender openCodeResender) Resend(ctx context.Context, turn turnlog.Turn, text string) (turnlog.ResendOutcome, string, string, error) {
	control := resender.manager.currentOpenCodeControl(turn.BindingID)
	if control == nil {
		return 0, "", "", errors.New("the OpenCode server is not running")
	}
	prompter, ok := control.controller.(interface {
		Prompt(ctx context.Context, sessionID, id, text string) error
	})
	if !ok {
		return 0, "", "", errors.New("the OpenCode controller cannot send a prompt")
	}
	id, err := openCodeMessageID(turn.NativeInputID)
	if err != nil {
		return turnlog.ResendRejected, "", "invalid_request", nil
	}
	err = prompter.Prompt(ctx, turn.NativeSessionID, id, text)
	var failure *managedopencode.PromptError
	switch {
	case err == nil:
		return turnlog.ResendAdmitted, "", "", nil
	case errors.As(err, &failure) && failure.DefiniteNoEffect:
		return turnlog.ResendRejected, "", "native_not_executed", nil
	}
	return turnlog.ResendUncertain, "", err.Error(), nil
}
