package claude

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const backgroundPromptID = "dd8d3aa8-267a-4520-9c0c-13299972e6b4"

func TestSelfStartedTurnReportsBusyAndIdle(t *testing.T) {
	// Recorded Claude stdout, with local paths and credential metadata redacted.
	frames := recording(t, "background_completion_turn.jsonl")
	c := runtimeController()
	c.managed = true
	c.stdin = &boundedWriter{count: -1}

	var kinds []string
	c.observe = func(kind string, _ error) { kinds = append(kinds, kind) }
	if err := c.Land(context.Background(), backgroundPromptID, "Run sleep 20 in the background"); err != nil {
		t.Fatal(err)
	}

	line := 2
	c.frame = func(json.RawMessage) {
		line++
		switch line {
		case 14: // Last background-task update, before the second init.
			if !slices.Equal(kinds, []string{"busy", "idle"}) {
				t.Errorf("callbacks before self-start init = %v, want [busy idle]", kinds)
			}
		case 15: // The controller has processed the self-start init.
			if !slices.Equal(kinds, []string{"busy", "idle", "busy"}) {
				t.Errorf("callbacks after self-start init = %v, want [busy idle busy]", kinds)
			}
		}
	}
	c.readLoop(strings.NewReader(strings.Join(frames, "\n")))
	if line != 17 || !slices.Equal(kinds, []string{"busy", "idle", "busy", "idle"}) {
		t.Fatalf("replayed through line %d with callbacks %v, want line 17 and [busy idle busy idle]", line, kinds)
	}
}

func TestLandedTurnReportsBusyOnce(t *testing.T) {
	c := runtimeController()
	c.managed = true
	c.stdin = &boundedWriter{count: -1}

	var kinds []string
	c.observe = func(kind string, _ error) { kinds = append(kinds, kind) }
	init := `{"type":"system","subtype":"init","session_id":"` + runtimeSession + `"}`
	feed(t, c, init)
	if len(kinds) != 0 {
		t.Fatalf("first init produced callbacks %v", kinds)
	}
	if err := c.Land(context.Background(), backgroundPromptID, "mail"); err != nil {
		t.Fatal(err)
	}
	c.readLoop(strings.NewReader(strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"` + runtimeSession + `","user_message_uuids":["` + backgroundPromptID + `"]}`,
		`{"type":"result","subtype":"success","session_id":"` + runtimeSession + `","user_message_uuid":"` + backgroundPromptID + `"}`,
	}, "\n")))
	if !slices.Equal(kinds, []string{"busy", "idle"}) {
		t.Fatalf("landed turn callbacks = %v, want [busy idle]", kinds)
	}
}

func TestQueuedLandingAcrossSelfStartedResult(t *testing.T) {
	for _, anotherSelfStart := range []bool{false, true} {
		name := "queued prompt starts next"
		if anotherSelfStart {
			name = "another self-start before queued prompt"
		}
		t.Run(name, func(t *testing.T) {
			const queuedID = "33333333-3333-4333-8333-333333333333"
			frames := recording(t, "background_completion_turn.jsonl")
			c := runtimeController()
			c.managed = true
			c.stdin = &boundedWriter{count: -1}

			var kinds []string
			c.observe = func(kind string, _ error) { kinds = append(kinds, kind) }
			if err := c.Land(context.Background(), backgroundPromptID, "Run sleep 20 in the background"); err != nil {
				t.Fatal(err)
			}

			line := 2
			c.frame = func(json.RawMessage) {
				line++
				if line == 14 {
					// Land arrives just before Claude reports the self-started init.
					if err := c.Land(context.Background(), queuedID, "Queued mail"); err != nil {
						t.Fatal(err)
					}
				}
			}

			queuedInit := strings.ReplaceAll(frames[0], backgroundPromptID, queuedID)
			queuedResult := strings.ReplaceAll(frames[7], backgroundPromptID, queuedID)
			want := []string{"busy", "idle", "busy", "idle"}
			if anotherSelfStart {
				// This init has no caller UUID, despite the queued prompt.
				frames = append(frames, frames[12:15]...)
				want = append(want, "busy", "idle")
			}
			frames = append(frames, queuedInit, queuedResult)
			want = append(want, "idle")

			c.readLoop(strings.NewReader(strings.Join(frames, "\n")))
			if !slices.Equal(kinds, want) {
				t.Fatalf("callbacks = %v, want %v", kinds, want)
			}
		})
	}
}
