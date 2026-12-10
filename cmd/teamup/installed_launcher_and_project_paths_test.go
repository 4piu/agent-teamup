package main

import (
	"strings"
	"testing"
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
