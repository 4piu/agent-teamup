package main

import (
	"testing"
)

// The menu must capture every byte a fast child writes before reporting done.
func TestReviewerChildOutputIsComplete(t *testing.T) {
	want := 200000
	short := 0
	for i := 0; i < 50; i++ {
		output, _, err := tuiRun(t.Context(), testCommand(t, commandFixture{Bytes: want}), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(output) != want {
			short++
		}
	}
	if short > 0 {
		t.Fatalf("%d of 50 runs lost output", short)
	}
}
