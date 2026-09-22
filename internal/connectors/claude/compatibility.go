package claude

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
)

const (
	compatibilityReceiptTimeout = 30 * time.Second
	compatibilityEnvelopePrefix = "<teamup_delivery id=\""
	compatibilityEnvelopeSuffix = "</teamup_delivery>"
)

type TerminalSubmitter interface {
	Submit(context.Context, string) error
}

type compatibilityWaiter struct {
	prompt string
	done   chan struct{}
	once   sync.Once
}

// CompatibilityDriver submits one caller-identified prompt and waits for
// Claude's UserPromptSubmit hook to echo the exact envelope. Its constructor
// selects either the idle-only terminal compatibility contract or Claude's
// native per-session inbox contract. Neither path retries after input starts.
type CompatibilityDriver struct {
	sessionID         string
	submitter         TerminalSubmitter
	timeout           time.Duration
	waitIdle          bool
	allowPasteWrapper bool

	mu          sync.Mutex
	waiters     map[string]*compatibilityWaiter
	idle        bool
	idleChanged chan struct{}
}

func NewCompatibilityDriver(sessionID string, submitter TerminalSubmitter) (*CompatibilityDriver, error) {
	return newPromptReceiptDriver(sessionID, submitter, true, true)
}

func NewSessionMessageDriver(sessionID string, submitter TerminalSubmitter) (*CompatibilityDriver, error) {
	return newPromptReceiptDriver(sessionID, submitter, false, false)
}

func newPromptReceiptDriver(sessionID string, submitter TerminalSubmitter, waitIdle, allowPasteWrapper bool) (*CompatibilityDriver, error) {
	canonical, err := canonicalSubject(sessionID)
	if err != nil || canonical != sessionID || submitter == nil {
		return nil, errors.New("canonical Claude session and prompt submitter are required")
	}
	return &CompatibilityDriver{
		sessionID: sessionID, submitter: submitter, timeout: compatibilityReceiptTimeout,
		waitIdle: waitIdle, allowPasteWrapper: allowPasteWrapper,
		waiters: make(map[string]*compatibilityWaiter), idleChanged: make(chan struct{}),
	}, nil
}

func (driver *CompatibilityDriver) Execute(ctx context.Context, deliveryID, text string) (DriverResponse, error) {
	prompt, err := compatibilityEnvelope(deliveryID, text)
	if err != nil {
		return DriverResponse{}, &DriverError{Operation: "validate", DefiniteNoEffect: true, Cause: err}
	}
	if driver.waitIdle {
		if err = driver.waitUntilIdle(ctx); err != nil {
			return DriverResponse{}, err
		}
	}
	waiter := &compatibilityWaiter{prompt: prompt, done: make(chan struct{})}
	driver.mu.Lock()
	if _, exists := driver.waiters[deliveryID]; exists {
		driver.mu.Unlock()
		return DriverResponse{}, &DriverError{Operation: "duplicate", DefiniteNoEffect: true, Cause: errors.New("delivery is already being submitted")}
	}
	driver.waiters[deliveryID] = waiter
	driver.mu.Unlock()
	defer func() {
		driver.mu.Lock()
		if driver.waiters[deliveryID] == waiter {
			delete(driver.waiters, deliveryID)
		}
		driver.mu.Unlock()
	}()

	if err = driver.submitter.Submit(ctx, prompt); err != nil {
		var effect *DriverError
		if errors.As(err, &effect) {
			return DriverResponse{}, effect
		}
		return DriverResponse{}, &DriverError{Operation: "submit", OutcomeUnknown: true, Cause: err}
	}
	timer := time.NewTimer(driver.timeout)
	defer timer.Stop()
	select {
	case <-waiter.done:
		return DriverResponse{
			Version: driverProtocolVersion, DeliveryID: deliveryID, NativeSessionID: driver.sessionID,
			Outcome: "succeeded", ReceiptState: "user_prompt_submit",
		}, nil
	case <-ctx.Done():
		return DriverResponse{}, &DriverError{Operation: "receipt", OutcomeUnknown: true, Cause: ctx.Err()}
	case <-timer.C:
		return DriverResponse{}, &DriverError{Operation: "receipt", OutcomeUnknown: true, Cause: errors.New("Claude hook receipt timed out")}
	}
}

// SetIdle is driven only by root-session Claude lifecycle hooks. Compatibility
// input is held outside the terminal while Claude is working, matching the
// conservative behavior of established tmux-based collaboration tools.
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

// ObserveUserPrompt returns true only when a currently executing delivery has
// the same native session, delivery ID, and complete submitted prompt.
func (driver *CompatibilityDriver) ObserveUserPrompt(sessionID, prompt string) bool {
	if sessionID != driver.sessionID {
		return false
	}
	canonicalPrompt := prompt
	if driver.allowPasteWrapper {
		var ok bool
		canonicalPrompt, ok = canonicalCompatibilityPrompt(prompt)
		if !ok {
			return false
		}
	}
	deliveryID := compatibilityEnvelopeID(canonicalPrompt)
	if deliveryID == "" {
		return false
	}
	driver.mu.Lock()
	waiter := driver.waiters[deliveryID]
	driver.mu.Unlock()
	if waiter == nil || waiter.prompt != canonicalPrompt {
		return false
	}
	waiter.once.Do(func() { close(waiter.done) })
	return true
}

// Claude may wrap one bracketed terminal paste in a documented pasted_content
// marker before exposing UserPromptSubmit.prompt. Accept only one complete
// wrapper with the same four-hex-character ID at both boundaries and no other
// prompt content.
func matchesCompatibilityPrompt(expected, observed string) bool {
	canonical, ok := canonicalCompatibilityPrompt(observed)
	return ok && canonical == expected
}

func canonicalCompatibilityPrompt(observed string) (string, bool) {
	if len(observed) > driverMaximumText+128 {
		return "", false
	}
	// Claude's terminal composer may retain line separators immediately around
	// one bracketed paste even when it was empty before submission. They carry
	// no prompt content; reject every other byte outside the exact envelope.
	observed = strings.Trim(observed, "\r\n")
	if strings.HasPrefix(observed, compatibilityEnvelopePrefix) {
		return observed, true
	}
	const prefix = `<pasted_content id="`
	if !strings.HasPrefix(observed, prefix) {
		return "", false
	}
	remainder := observed[len(prefix):]
	if len(remainder) < 4 || !fourHexCharacters(remainder[:4]) || !strings.HasPrefix(remainder[4:], `">`+"\n") {
		return "", false
	}
	id := remainder[:4]
	body := remainder[7:]
	closing := "\n</pasted_content id=\"" + id + "\">"
	if strings.HasSuffix(body, closing) {
		return strings.TrimSuffix(body, closing), true
	}
	return "", false
}

func fourHexCharacters(value string) bool {
	if len(value) != 4 {
		return false
	}
	for _, character := range value {
		if !((character >= '0' && character <= '9') || (character >= 'a' && character <= 'f')) {
			return false
		}
	}
	return true
}

func compatibilityEnvelope(deliveryID, text string) (string, error) {
	if !validDriverDeliveryID(deliveryID) || text == "" || strings.IndexByte(text, 0) >= 0 {
		return "", errors.New("valid Teamup delivery and non-empty NUL-free text are required")
	}
	prompt := compatibilityEnvelopePrefix + deliveryID + "\">\n" + text + "\n" + compatibilityEnvelopeSuffix
	if len(prompt) > driverMaximumText {
		return "", errors.New("Claude compatibility prompt exceeds its bound")
	}
	return prompt, nil
}

func compatibilityEnvelopeID(prompt string) string {
	if len(prompt) > driverMaximumText || !strings.HasPrefix(prompt, compatibilityEnvelopePrefix) || !strings.HasSuffix(prompt, "\n"+compatibilityEnvelopeSuffix) {
		return ""
	}
	remainder := prompt[len(compatibilityEnvelopePrefix):]
	end := strings.Index(remainder, "\">\n")
	if end < 0 {
		return ""
	}
	deliveryID := remainder[:end]
	if !validDriverDeliveryID(deliveryID) {
		return ""
	}
	return deliveryID
}

var _ NativeDriver = (*CompatibilityDriver)(nil)
