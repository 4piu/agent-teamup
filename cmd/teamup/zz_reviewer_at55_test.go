package main

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// startChild must deliver every byte a fast child writes before reporting done.
func TestReviewerChildOutputIsComplete(t *testing.T) {
	want := 200000
	short := 0
	for i := 0; i < 50; i++ {
		r, err := startChild("/bin/sh", []string{"-c", "head -c 200000 /dev/zero"})
		if err != nil {
			t.Fatal(err)
		}
		var got strings.Builder
		for e := range r.events {
			got.WriteString(e.text)
		}
		if got.Len() != want {
			short++
		}
	}
	if short > 0 {
		t.Fatalf("%d of 50 runs lost output", short)
	}
}

// Leaving the multi-connector confirm screen must not leave queued commands
// that a later, unrelated confirmed action then runs.
func TestReviewerAbandonedConnectorQueueDoesNotLeak(t *testing.T) {
	m := newTUIModel("/bin/true")
	m.screen, m.setupIndex = screenSetup, 2
	m.harnesses = []harnessChoice{{id: "claude", available: true, selected: true}, {id: "codex", available: true, selected: true}}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenConfirm {
		t.Fatalf("screen=%v", m.screen)
	}
	shown := quoteArgv(m.executable, m.action.Argv)
	if len(m.pending) > 0 {
		t.Errorf("confirm shows only %q but %d more commands are queued to run without their own confirmation: %q", shown, len(m.pending), m.pending)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.pending) > 0 {
		t.Errorf("after Esc from confirm, %d queued commands remain: %q", len(m.pending), m.pending)
	}
}
