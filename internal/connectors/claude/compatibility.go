package claude

import (
	"context"
	"errors"
	"strings"
	"sync"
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

	mu          sync.Mutex
	idle        bool
	idleChanged chan struct{}
}

func NewCompatibilityDriver(sessionID string, submitter TerminalSubmitter) (*CompatibilityDriver, error) {
	return newPromptDriver(sessionID, submitter, true)
}

func NewSessionMessageDriver(sessionID string, submitter TerminalSubmitter) (*CompatibilityDriver, error) {
	return newPromptDriver(sessionID, submitter, false)
}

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
