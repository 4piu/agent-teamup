package claude

import (
	"bytes"
	"encoding/json"
	"strings"
)

// FailureObservation keeps constant-size evidence from one process's stream;
// it does not retain a transcript or turn history. The controller feeds it only
// after checking each frame's session identity.
type FailureObservation struct {
	assistantSeen bool
	authPending   bool
	last          *NativeFailure
}

// Observe accepts native stream frames for model-free mapping tests and native
// launch diagnostics. An invalid frame cannot supply classification evidence.
func (o *FailureObservation) Observe(frame json.RawMessage) {
	var event streamEnvelope
	if json.Unmarshal(frame, &event) != nil {
		o.authPending = false
		return
	}
	o.observe(event)
}

func (o *FailureObservation) observe(event streamEnvelope) {
	if event.ParentToolUseID.present && !event.ParentToolUseID.root() {
		return
	}
	switch event.Type {
	case "assistant":
		o.last = nil
		o.assistantSeen = true
		var code string
		if json.Unmarshal(event.Error, &code) == nil && code == "authentication_failed" {
			o.authPending = true
		}
	case "result":
		o.last = nil
		if event.IsError && !event.stopped() {
			var turns int64
			zero := len(event.NumTurns) > 0 && !bytes.Equal(bytes.TrimSpace(event.NumTurns), []byte("null")) && json.Unmarshal(event.NumTurns, &turns) == nil && turns == 0
			o.last = &NativeFailure{auth: o.authPending, unavailable: event.Subtype == "error_during_execution" && zero && !o.assistantSeen}
		}
		o.authPending = false
	}
}

// Failure snapshots the last error result with the process's stderr. Nil means
// no error result has been observed. Stderr alone never establishes a class.
func (o FailureObservation) Failure(stderr string) error {
	if o.last == nil {
		return nil
	}
	result := *o.last
	result.unavailable = result.unavailable && strings.Contains(stderr, "No conversation found with session ID")
	return &result
}

// NativeFailure carries only evidence for the two Claude shapes recorded in
// the decoder. A result with any other shape remains an unclassified native failure.
type NativeFailure struct {
	auth        bool
	unavailable bool
	stderr      *boundedBuffer
}

func (*NativeFailure) Error() string                { return "Claude returned an error result" }
func (e *NativeFailure) AuthenticationFailed() bool { return e != nil && e.auth }
func (e *NativeFailure) ConversationUnavailable() bool {
	if e == nil || !e.unavailable {
		return false
	}
	if e.stderr != nil {
		return strings.Contains(e.stderr.String(), "No conversation found with session ID")
	}
	return true
}

// NativeFailure preserves the structured result and its bounded stderr source.
// The pipes are read independently; Stop drains stderr before the actor makes
// its final classification, so a diagnostic arriving after the result is kept.
func (c *Controller) NativeFailure() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failureObservation.last == nil {
		return nil
	}
	result := *c.failureObservation.last
	result.stderr = c.stderr
	// Without a stderr pipe the structured result alone cannot prove that
	// this conversation is unavailable.
	if result.stderr == nil {
		result.unavailable = false
	}
	return &result
}
