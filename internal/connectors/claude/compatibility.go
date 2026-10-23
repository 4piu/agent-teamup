package claude

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

type TerminalSubmitter interface {
	Submit(context.Context, string) error
}

// CompatibilityDriver submits wake-up lines through Claude's per-session
// inbox or, for the terminal compatibility route, into the bound tmux pane
// only while Claude reports itself idle.
type CompatibilityDriver struct {
	sessionID string
	submitter TerminalSubmitter
	waitIdle  bool
	// numbered marks each line for Claude's session messaging socket.
	numbered bool

	mu          sync.Mutex
	idle        bool
	idleChanged chan struct{}
}

func NewCompatibilityDriver(sessionID string, submitter TerminalSubmitter) (*CompatibilityDriver, error) {
	return newPromptDriver(sessionID, submitter, true)
}

func NewSessionMessageDriver(sessionID string, submitter TerminalSubmitter) (*CompatibilityDriver, error) {
	driver, err := newPromptDriver(sessionID, submitter, false)
	if driver != nil {
		driver.numbered = true
	}
	return driver, err
}

// socketWakeSequence numbers wake-up lines sent to Claude's session messaging
// socket by this process.
//
// Decision: end each such line with "(wake N)", N counting this process's
// socket wake-ups. Serves: BYOC Claude wake-ups are not dropped. Evidence:
// Claude Code 2.1.288 and 2.1.299 peer-guard drop a message whose body equals
// the same sender's last admitted one within 30 s, keying a sender without a
// name by its process ID; five such drops left one session unwoken for up to
// ten minutes (2026-10-15). The wake-up carries no per-emission server value,
// so the count is this process's, matching that key. Alternatives: a sender
// name alone (identical bodies still drop); relying on reminders (ten-minute
// gaps, and only when the text changes). Cost: a few characters per line.
// Limits: this avoids only the identical-body drop. It does not bypass the
// guard's separate rate limit, prove every socket write was admitted, or
// make a wake-up certain; an uncertain earlier write is never retried, and
// the next distinct submission simply gets the next number. The count lives
// for the process, so a reattached room or target in the same process cannot
// repeat a line. The tmux route types into the terminal and is not a peer
// message.
var socketWakeSequence atomic.Uint64

func newPromptDriver(sessionID string, submitter TerminalSubmitter, waitIdle bool) (*CompatibilityDriver, error) {
	canonical, err := canonicalSubject(sessionID)
	if err != nil || canonical != sessionID || submitter == nil {
		return nil, errors.New("canonical Claude session and prompt submitter are required")
	}
	return &CompatibilityDriver{sessionID: sessionID, submitter: submitter, waitIdle: waitIdle, idleChanged: make(chan struct{})}, nil
}

// Wake submits one line. The terminal route waits until Claude is idle, so it
// never types into a working turn.
func (driver *CompatibilityDriver) Wake(ctx context.Context, text string) error {
	if text == "" || strings.IndexByte(text, 0) >= 0 {
		return &DriverError{Operation: "validate", DefiniteNoEffect: true, Cause: errors.New("invalid wake-up text")}
	}
	if driver.waitIdle {
		if err := driver.waitUntilIdle(ctx); err != nil {
			return err
		}
	}
	if driver.numbered {
		text = fmt.Sprintf("%s (wake %d)", text, socketWakeSequence.Add(1))
	}
	return driver.submitter.Submit(ctx, text)
}

func (driver *CompatibilityDriver) WakePrompt(ctx context.Context, prompt connectorchat.WakePrompt) error {
	if driver.waitIdle {
		if err := driver.waitUntilIdle(ctx); err != nil {
			return err
		}
	}
	driver.mu.Lock()
	idle := driver.idle
	driver.mu.Unlock()
	text := prompt.Summary
	if idle && prompt.Content != "" {
		text = prompt.Content
	}
	if text == "" || strings.IndexByte(text, 0) >= 0 {
		return &DriverError{Operation: "validate", DefiniteNoEffect: true, Cause: errors.New("invalid wake-up text")}
	}
	if driver.numbered {
		suffix := fmt.Sprintf(" (wake %d)", socketWakeSequence.Add(1))
		if text == prompt.Content && prompt.MaxBytes > 0 && len(text)+len(suffix) > prompt.MaxBytes {
			text = prompt.Summary
		}
		text += suffix
	}
	return driver.submitter.Submit(ctx, text)
}

// SetIdle is driven only by root-session Claude lifecycle hooks.
func (driver *CompatibilityDriver) SetIdle(idle bool) {
	driver.mu.Lock()
	if driver.idle != idle {
		driver.idle = idle
		close(driver.idleChanged)
		driver.idleChanged = make(chan struct{})
	}
	driver.mu.Unlock()
}

func (driver *CompatibilityDriver) waitUntilIdle(ctx context.Context) error {
	for {
		driver.mu.Lock()
		if driver.idle {
			driver.mu.Unlock()
			return nil
		}
		changed := driver.idleChanged
		driver.mu.Unlock()
		select {
		case <-ctx.Done():
			return &DriverError{Operation: "wait-idle", DefiniteNoEffect: true, Cause: ctx.Err()}
		case <-changed:
		}
	}
}

var _ WakeTarget = (*CompatibilityDriver)(nil)
