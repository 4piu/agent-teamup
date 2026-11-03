package claude

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	hookSession      = "022d94ba-a90e-4746-a994-339f9d4aa79f"
	otherHookSession = "5b0e6c7e-6f0b-4a43-9f5b-5a4bd3e7c0aa"
)

// hookEvents is what the project's installed SessionStart hooks make Claude
// emit while a request is in flight (recorded in the live install probe): the
// first events to carry a session ID.
func hookEvents(session string) []string {
	return []string{
		`{"type":"system","subtype":"hook_started","session_id":"` + session + `","uuid":"c9feb47c-3c22-4949-9fe3-1c98ceaa15ab"}`,
		`{"type":"system","subtype":"hook_response","session_id":"` + session + `","uuid":"9c7866e1-40ae-415e-b63d-6ed95de7cfa7"}`,
	}
}

const oneModel = `{"models":[{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus"}]}`

// The first session ID a process announces is its identity, not a change
// (host s9 Capabilities): the model-free list_models probe has none when it
// writes, and the project's hooks announce one before the answer.
func TestListModelsAdoptsTheFirstSessionAnnouncedByHooks(t *testing.T) {
	s := newUnstartedClaude(t)
	done := make(chan error, 1)
	go func() { _, err := s.ListModels(testContext(t)); done <- err }()
	id, _ := s.next(t)
	s.answer(t, hookEvents(hookSession)...)
	s.answer(t, success(id, oneModel))
	if err := <-done; err != nil {
		t.Fatalf("list_models failed: %v", err)
	}
	if got := s.currentSessionID(); got != hookSession {
		t.Fatalf("identity = %q, want %q", got, hookSession)
	}
}

// A different ID announced after the identity is set still fails the request.
func TestADifferentSessionDuringALaterRequestStillFails(t *testing.T) {
	s := newUnstartedClaude(t)
	first := make(chan error, 1)
	go func() { _, err := s.ListModels(testContext(t)); first <- err }()
	id, _ := s.next(t)
	s.answer(t, hookEvents(hookSession)...)
	s.answer(t, success(id, oneModel))
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	// A bound far past the test's own wait, so a deadline can never be
	// mistaken for the identity rejection.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	go func() { _, err := s.ListModels(ctx); second <- err }()
	s.next(t)
	// The stream fails on the first event naming another session, so the
	// request ends without an answer; nothing more is read from the pipe.
	s.answer(t, hookEvents(otherHookSession)[0])
	select {
	case err := <-second:
		var failure *ControllerError
		if !errors.As(err, &failure) {
			t.Fatalf("error = %v, want a controller error", err)
		}
		var cause *ControllerError
		if !errors.As(failure.Cause, &cause) || cause.Kind != ErrorProtocol || !strings.Contains(cause.Message, "changed native session identity") {
			t.Fatalf("request ended with %v, want the session-identity protocol failure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the request did not end after a different session ID")
	}
	if got := s.currentSessionID(); got != hookSession {
		t.Fatalf("identity moved to %q", got)
	}
}

// A new worker's process: its first request, with hooks announcing the ID,
// succeeds and reports that session.
func TestFirstRequestOfANewProcessWithHooksSucceeds(t *testing.T) {
	s := newUnstartedClaude(t)
	type read struct {
		applied AppliedSettings
		err     error
	}
	done := make(chan read, 1)
	go func() { v, err := s.GetAppliedSettings(testContext(t)); done <- read{v, err} }()
	id, _ := s.next(t)
	s.answer(t, hookEvents(hookSession)...)
	s.answer(t, success(id, recordedSettingsHaiku))
	got := <-done
	if got.err != nil {
		t.Fatalf("first request failed: %v", got.err)
	}
	if got.applied.SessionID != hookSession {
		t.Fatalf("applied session = %q", got.applied.SessionID)
	}
}
