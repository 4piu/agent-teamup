package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"
	"unicode/utf8"
)

// controlErrorCode is the shape of a native error_code worth keeping. A string
// code of another shape is dropped, so its answer classifies as an error
// without a code (conservatively unknown) rather than failing the stream.
var controlErrorCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ModelOption is one row of the session's own list_models answer: the
// alias Claude accepts (Value), the model it resolves to, and its label.
// The list is what this session offers, not an entitlement or an exhaustive
// list of accepted IDs.
type ModelOption struct {
	Value         string
	ResolvedModel string
	DisplayName   string
	Efforts       []string
}

// AppliedSettings is get_settings' applied model and effort for the
// session that answered. A nil Model or Effort is Claude reporting null. It
// is the session setting for coming turns, not the model that served any
// turn (Runtime reports that).
type AppliedSettings struct {
	SessionID  string
	Model      *string
	Effort     *string
	ObservedAt time.Time
}

// ModelRefusal is Claude's error answer to set_model, with the applied
// settings read right after it (nil when that read failed). Whether the
// refusal changed nothing is the caller's judgement from Applied.
type ModelRefusal struct {
	Code    string
	Message string
	Applied *AppliedSettings
}

func (r *ModelRefusal) Error() string { return "Claude refused the model: " + r.Message }

// ErrNotIdle is the cause of a definite SetModel refusal while a delivery or
// a turn Claude started itself is open, or another switch is running.
var ErrNotIdle = errors.New("the native session is not idle")

// ListModels asks the session for the models it offers (list_models).
func (c *Controller) ListModels(ctx context.Context) ([]ModelOption, error) {
	outcome, _, err := c.request(ctx, "list_models", map[string]any{"subtype": "list_models"})
	if err == nil && outcome.subtype != "success" {
		err = &ControllerError{Kind: ErrorProtocol, Operation: "list_models", Message: "Claude refused the request: " + outcome.message}
	}
	if err != nil {
		return nil, err
	}
	var answer struct {
		Models []map[string]json.RawMessage `json:"models"`
	}
	if json.Unmarshal(outcome.payload, &answer) != nil || answer.Models == nil {
		return nil, &ControllerError{Kind: ErrorProtocol, Operation: "list_models", Message: "the model list is malformed"}
	}
	options := make([]ModelOption, 0, len(answer.Models))
	for _, row := range answer.Models {
		var option ModelOption
		value, ok1 := controlString(row["value"])
		resolved, ok2 := controlString(row["resolvedModel"])
		display, ok3 := controlString(row["displayName"])
		if !ok1 || !ok2 || !ok3 {
			return nil, &ControllerError{Kind: ErrorProtocol, Operation: "list_models", Message: "a model row is malformed"}
		}
		option.Value, option.ResolvedModel, option.DisplayName = value, resolved, display
		if raw, present := row["supportsEffort"]; present {
			var supported bool
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &supported) != nil {
				return nil, &ControllerError{Kind: ErrorProtocol, Operation: "list_models", Message: "a model's effort capability is malformed"}
			}
			if supported {
				if json.Unmarshal(row["supportedEffortLevels"], &option.Efforts) != nil || len(option.Efforts) == 0 {
					return nil, &ControllerError{Kind: ErrorProtocol, Operation: "list_models", Message: "a model's effort levels are missing"}
				}
				seen := map[string]bool{}
				for _, effort := range option.Efforts {
					if effort == "" || !utf8.ValidString(effort) || bytes.IndexByte([]byte(effort), 0) >= 0 || seen[effort] {
						return nil, &ControllerError{Kind: ErrorProtocol, Operation: "list_models", Message: "a model's effort levels are malformed"}
					}
					seen[effort] = true
				}
			}
		}
		options = append(options, option)
	}
	return options, nil
}

// ApplyEffort is the model-free native primitive observed in the Claude
// probe: apply_flag_settings {settings:{effortLevel}}, then get_settings.
// The adapter validates against a fresh ListModels before calling this: Claude
// itself acknowledges invalid levels, so a success answer is never proof that
// an effort was applied. The returned pair is deliberately unjudged.
func (c *Controller) ApplyEffort(ctx context.Context, effort string) (AppliedSettings, error) {
	if effort == "" || !utf8.ValidString(effort) || bytes.IndexByte([]byte(effort), 0) >= 0 {
		return AppliedSettings{}, &ControllerError{Kind: ErrorProtocol, Operation: "apply_flag_settings", Message: "the effort name is invalid", DefiniteNoEffect: true}
	}
	return c.applyFlags(ctx, map[string]any{"effortLevel": effort})
}

// ApplyModelSettings is an atomic native flag request. Its caller
// validates user choices first and judges only the subsequent read-back pair.
func (c *Controller) ApplyModelSettings(ctx context.Context, model string, effort *string) (AppliedSettings, error) {
	if model == "" {
		return AppliedSettings{}, errors.New("model is required")
	}
	settings := map[string]any{"model": model, "effortLevel": effort}
	return c.applyFlags(ctx, settings)
}

func (c *Controller) applyFlags(ctx context.Context, settings map[string]any) (AppliedSettings, error) {
	if err := ctx.Err(); err != nil {
		return AppliedSettings{}, &ControllerError{Kind: ErrorTimeout, Operation: "apply_flag_settings", Message: "cancelled before native input", DefiniteNoEffect: true, Cause: err}
	}
	c.mu.Lock()
	if err := c.readyLocked("apply_flag_settings"); err != nil {
		c.mu.Unlock()
		return AppliedSettings{}, err
	}
	if c.configuring || !c.idleLocked() {
		c.mu.Unlock()
		return AppliedSettings{}, &ControllerError{Kind: ErrorProtocol, Operation: "apply_flag_settings", Message: "the native session is not idle", DefiniteNoEffect: true, Cause: ErrNotIdle}
	}
	c.configuring = true
	c.mu.Unlock()
	defer func() { c.mu.Lock(); c.configuring = false; c.mu.Unlock() }()
	outcome, session, err := c.request(ctx, "apply_flag_settings", map[string]any{"subtype": "apply_flag_settings", "settings": settings})
	if err != nil {
		return AppliedSettings{}, err
	}
	if outcome.subtype != "success" {
		return AppliedSettings{}, &ControllerError{Kind: ErrorProtocol, Operation: "apply_flag_settings", Message: "Claude refused the effort", OutcomeUnknown: true}
	}
	applied, err := c.GetAppliedSettings(ctx)
	if err != nil {
		return AppliedSettings{}, err
	}
	if applied.SessionID != session {
		return AppliedSettings{}, &ControllerError{Kind: ErrorProtocol, Operation: "apply_flag_settings", Message: "the session changed during the switch", OutcomeUnknown: true}
	}
	return applied, nil
}

// GetAppliedSettings reads the session's applied model and effort
// (get_settings). It does not need an idle session.
func (c *Controller) GetAppliedSettings(ctx context.Context) (AppliedSettings, error) {
	outcome, session, err := c.request(ctx, "get_settings", map[string]any{"subtype": "get_settings"})
	if err == nil && outcome.subtype != "success" {
		err = &ControllerError{Kind: ErrorProtocol, Operation: "get_settings", Message: "Claude refused the request: " + outcome.message}
	}
	if err != nil {
		return AppliedSettings{}, err
	}
	return appliedFrom(outcome, session)
}

// SetModel switches the session's model for its coming turns (set_model)
// and reads the applied settings back. Claude answers set_model only after
// one validation call to the model, so this writes set_model at most once
// and never repeats it.
//
// It is admitted only on an initialized, healthy, idle session. From
// admission until the readback ends, Submit refuses new input, so no turn
// starts between the idle check and the switch; a delivery Submit has
// already registered makes the session not idle. The guard is released on
// every return.
//
// Before the write, every error has DefiniteNoEffect (ErrNotIdle when the
// session is busy). Once the write begins, a lost or failed answer is
// OutcomeUnknown; Claude's error answer is OutcomeUnknown with a
// *ModelRefusal cause. On success the readback is returned unjudged.
func (c *Controller) SetModel(ctx context.Context, model string) (AppliedSettings, error) {
	if model == "" || !utf8.ValidString(model) || bytes.IndexByte([]byte(model), 0) >= 0 {
		return AppliedSettings{}, &ControllerError{Kind: ErrorProtocol, Operation: "set_model", Message: "the model name is invalid", DefiniteNoEffect: true}
	}
	if err := ctx.Err(); err != nil {
		return AppliedSettings{}, &ControllerError{Kind: ErrorTimeout, Operation: "set_model", Message: "the switch was cancelled before native input", DefiniteNoEffect: true, Cause: err}
	}
	c.mu.Lock()
	if err := c.readyLocked("set_model"); err != nil {
		c.mu.Unlock()
		return AppliedSettings{}, err
	}
	if c.configuring || !c.idleLocked() {
		c.mu.Unlock()
		return AppliedSettings{}, &ControllerError{Kind: ErrorProtocol, Operation: "set_model", Message: "the native session is not idle", DefiniteNoEffect: true, Cause: ErrNotIdle}
	}
	c.configuring = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.configuring = false
		c.mu.Unlock()
	}()

	outcome, session, err := c.request(ctx, "set_model", map[string]any{"subtype": "set_model", "model": model})
	if err != nil {
		return AppliedSettings{}, err
	}
	if outcome.subtype != "success" {
		// Claude answered with an error: read what is applied now.
		refusal := &ModelRefusal{Code: outcome.code, Message: outcome.message}
		if applied, readErr := c.GetAppliedSettings(ctx); readErr == nil && applied.SessionID == session {
			refusal.Applied = &applied
		}
		return AppliedSettings{}, &ControllerError{Kind: ErrorProtocol, Operation: "set_model", Message: "Claude refused the model", OutcomeUnknown: true, Cause: refusal}
	}
	applied, err := c.GetAppliedSettings(ctx)
	if err != nil {
		return AppliedSettings{}, &ControllerError{Kind: ErrorProtocol, Operation: "set_model", Message: "the applied settings could not be read after the switch", OutcomeUnknown: true, Cause: err}
	}
	if applied.SessionID != session {
		return AppliedSettings{}, &ControllerError{Kind: ErrorProtocol, Operation: "set_model", Message: "the session changed during the switch", OutcomeUnknown: true}
	}
	return applied, nil
}

// readyLocked refuses a control request the session cannot answer yet or
// any more. Every refusal is before native input.
func (c *Controller) readyLocked(operation string) error {
	if c.terminalErr != nil {
		return &ControllerError{Kind: ErrorTransport, Operation: operation, Message: "transport is closed", DefiniteNoEffect: true, Cause: c.terminalErr}
	}
	select {
	case <-c.done:
		return &ControllerError{Kind: ErrorTransport, Operation: operation, Message: "the native process has exited", DefiniteNoEffect: true}
	default:
	}
	if (!c.initialized || c.sessionID == "") && operation != "initialize" && operation != "list_models" && operation != "get_settings" && operation != "get_usage" && operation != "get_context_usage" && !(c.managed && c.sessionID != "" && operation == "apply_flag_settings") {
		return &ControllerError{Kind: ErrorProtocol, Operation: operation, Message: "the native session is not initialized", DefiniteNoEffect: true}
	}
	return nil
}

// request writes one correlated control request and waits for its answer.
// It returns the answer, success or error, and the session it was sent to;
// err is for a request that got no answer. Once the write begins, err is
// OutcomeUnknown.
func (c *Controller) request(ctx context.Context, operation string, body map[string]any) (controlOutcome, string, error) {
	if err := ctx.Err(); err != nil {
		return controlOutcome{}, "", &ControllerError{Kind: ErrorTimeout, Operation: operation, Message: "cancelled before native input", DefiniteNoEffect: true, Cause: err}
	}
	c.mu.Lock()
	if err := c.readyLocked(operation); err != nil {
		c.mu.Unlock()
		return controlOutcome{}, "", err
	}
	session := c.sessionID
	requestID, err := randomControlID()
	if err != nil {
		c.mu.Unlock()
		return controlOutcome{}, "", &ControllerError{Kind: ErrorProtocol, Operation: operation, Message: "no control ID", DefiniteNoEffect: true, Cause: err}
	}
	response := make(chan controlOutcome, 1)
	c.controls[requestID] = response
	c.mu.Unlock()

	if err = c.writeControl(ctx, operation, map[string]any{"type": "control_request", "request_id": requestID, "request": body}); err != nil {
		c.removeControl(requestID)
		return controlOutcome{}, session, err
	}
	select {
	case outcome := <-response:
		if outcome.err != nil {
			return outcome, session, &ControllerError{Kind: ErrorTransport, Operation: operation, Message: "control response was lost", OutcomeUnknown: true, Cause: outcome.err}
		}
		// The first session a process announces is its identity, not a
		// change: a request written before any ID existed (the model-free
		// probe, a new worker's first request) sees the project's hooks
		// announce it. Only a different ID from one already held is a change;
		// accept already fails the stream for that, and this stays the
		// request's own check.
		current := c.currentSessionID()
		if session == "" {
			session = current
		} else if current != session {
			return outcome, session, &ControllerError{Kind: ErrorProtocol, Operation: operation, Message: "the session changed during the request", OutcomeUnknown: true}
		}
		return outcome, session, nil
	case <-ctx.Done():
		c.removeControl(requestID)
		return controlOutcome{}, session, &ControllerError{Kind: ErrorTimeout, Operation: operation, Message: ctx.Err().Error(), OutcomeUnknown: true, Cause: ctx.Err()}
	}
}

// writeControl writes one control frame within ctx, so a caller holding the
// configuration guard never waits on native input without a bound, and the
// writer never writes after it returns. A frame Claude already received may
// still take effect later; that stays unknown and is never repeated.
//
// Decision: waiting for the writer slot ends with ctx and writes nothing;
// the write itself runs under ctx's deadline on stdin. A deadline with no
// byte written is a definite no-effect and leaves the session as it is; a
// partly written frame leaves the stream untrustworthy, so the controller
// fails it and ends the process, the only case that does. Serves: a switch
// or its readback ends within the step timeout, and a session is never ended
// merely because another writer was busy. Evidence: the stdin from
// exec.Cmd.StdinPipe is an os.Pipe end, whose Write returns at its write
// deadline. Alternatives: closing stdin and ending the process on every
// timeout, which kills a session that was only waiting behind another
// writer; abandoning a writer that may still write; holding the guard until
// the write returns, which is unbounded. Cost: the deadline is sticky on the
// shared stdin, so it is cleared on every path before the slot is released,
// or a later deadline-free Submit write would fail at once.
func (c *Controller) writeControl(ctx context.Context, operation string, frame map[string]any) error {
	return c.writeBounded(ctx, operation, frame)
}

// appliedFrom decodes get_settings' applied.model and applied.effort. Both
// keys are required; each is a non-empty string or null.
func appliedFrom(outcome controlOutcome, session string) (AppliedSettings, error) {
	malformed := &ControllerError{Kind: ErrorProtocol, Operation: "get_settings", Message: "the applied settings are malformed"}
	var answer struct {
		Applied map[string]json.RawMessage `json:"applied"`
	}
	if json.Unmarshal(outcome.payload, &answer) != nil || answer.Applied == nil {
		return AppliedSettings{}, malformed
	}
	model, ok := nullableControlString(answer.Applied, "model")
	if !ok {
		return AppliedSettings{}, malformed
	}
	effort, ok := nullableControlString(answer.Applied, "effort")
	if !ok {
		return AppliedSettings{}, malformed
	}
	return AppliedSettings{SessionID: session, Model: model, Effort: effort, ObservedAt: time.Now().UTC()}, nil
}

func controlString(raw json.RawMessage) (string, bool) {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil || value == "" || !utf8.ValidString(value) || bytes.IndexByte([]byte(value), 0) >= 0 {
		return "", false
	}
	return value, true
}

// nullableControlString reads a required key that is a string or null.
func nullableControlString(object map[string]json.RawMessage, key string) (*string, bool) {
	raw, present := object[key]
	if !present {
		return nil, false
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, true
	}
	value, ok := controlString(raw)
	if !ok {
		return nil, false
	}
	return &value, true
}
