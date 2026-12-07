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
		r, err := startChild(testCommand(t, commandFixture{Bytes: want}), nil)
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
	m := newTUIModel(testCommand(t, commandFixture{}))
	m.screen, m.setupIndex = screenSetup, 2
	m.harnesses = []harnessChoice{{id: "claude", available: true, selected: true}, {id: "codex", available: true, selected: true}}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenConfirm {
		t.Fatalf("screen=%v", m.screen)
	}
	if len(m.followups) != 1 || m.runner != nil {
		t.Fatalf("first command must wait for confirmation, with one follow-up: %v", m.followups)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(m.followups) > 0 {
		t.Errorf("after Esc from confirm, queued commands remain: %v", m.followups)
	}
}
