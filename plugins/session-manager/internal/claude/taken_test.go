package claude

import (
	"sync"
	"testing"
)

const takenCommand = "0b0d2b5e-3c0b-4f9a-9c6f-6a1d2f0c9e11"

func takenRecorder(c *Controller, managed bool) (*sync.Mutex, *[]string) {
	var mu sync.Mutex
	var got []string
	c.mu.Lock()
	c.managed = managed
	c.taken = func(id string) { mu.Lock(); got = append(got, id); mu.Unlock() }
	c.mu.Unlock()
	return &mu, &got
}

func TestManagedClaudeReportsOnlyAStartedCommandAsTaken(t *testing.T) {
	scripted := newScriptedClaude(t)
	mu, got := takenRecorder(scripted.Controller, true)
	scripted.answer(t, `{"type":"command_lifecycle","command_uuid":"`+takenCommand+`","session_id":"`+scriptedSession+`","state":"queued"}`)
	scripted.answer(t, `{"type":"command_lifecycle","command_uuid":"not-a-uuid","session_id":"`+scriptedSession+`","state":"started"}`)
	// A barrier: events are handled in order, so a later system event proves the earlier ones were.
	scripted.answer(t, `{"type":"system","subtype":"status","session_id":"`+scriptedSession+`"}`)
	mu.Lock()
	if len(*got) != 0 {
		t.Fatalf("taken before started: %v", *got)
	}
	mu.Unlock()
	scripted.answer(t, `{"type":"command_lifecycle","command_uuid":"`+takenCommand+`","session_id":"`+scriptedSession+`","state":"started"}`)
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(*got) == 1 })
	scripted.answer(t, `{"type":"command_lifecycle","command_uuid":"`+takenCommand+`","session_id":"`+scriptedSession+`","state":"completed"}`)
	scripted.answer(t, `{"type":"system","subtype":"status","session_id":"`+scriptedSession+`"}`)
	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 1 || (*got)[0] != takenCommand {
		t.Fatalf("got %v", *got)
	}
}

func TestUnmanagedClaudeReportsNothingTaken(t *testing.T) {
	scripted := newScriptedClaude(t)
	mu, got := takenRecorder(scripted.Controller, false)
	scripted.answer(t, `{"type":"command_lifecycle","command_uuid":"`+takenCommand+`","session_id":"`+scriptedSession+`","state":"started"}`)
	scripted.answer(t, `{"type":"system","subtype":"status","session_id":"`+scriptedSession+`"}`)
	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 0 {
		t.Fatalf("got %v", *got)
	}
}
