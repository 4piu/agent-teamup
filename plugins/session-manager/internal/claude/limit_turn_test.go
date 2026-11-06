package claude

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A prompt admitted during the preceding turn must retain its identity when
// Claude later takes it and that second turn reaches a usage limit.
func TestReviewerLimitedQueuedTurnNamesItsRequest(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(fmt.Sprintf("queued=%v", queued), func(t *testing.T) {
			const first = "11111111-1111-4111-8111-111111111111"
			const second = "22222222-2222-4222-8222-222222222222"
			got := make(chan LimitedTurn, 1)
			idle := make(chan struct{}, 2)
			p := newPipedClaude(t, func(c *Controller) {
				c.managed = true
				c.limited = func(turn LimitedTurn) { got <- turn }
				c.observe = func(kind string, _ error) {
					if kind == "idle" {
						idle <- struct{}{}
					}
				}
			})
			write := func(frame string) {
				t.Helper()
				if _, err := p.answers.Write([]byte(frame + "\n")); err != nil {
					t.Fatal(err)
				}
			}
			lifecycle := func(id, state string) {
				t.Helper()
				write(fmt.Sprintf(`{"type":"command_lifecycle","command_uuid":%q,"session_id":%q,"state":%q}`, id, scriptedSession, state))
			}
			land := func(id string) {
				t.Helper()
				if err := p.Land(context.Background(), id, "mail"); err != nil {
					t.Fatal(err)
				}
				p.drain(t)
				lifecycle(id, "queued")
			}
			started := func(id string) {
				write(`{"type":"command_lifecycle","command_uuid":"` + id + `","session_id":"` + scriptedSession + `","state":"started"}`)
			}
			resultOf := func(id string) string {
				return `{"type":"result","user_message_uuid":"` + id + `","session_id":"` + scriptedSession + `","is_error":false}`
			}
			land(first)
			started(first)
			if queued {
				land(second)
			}
			write(resultOf(first))
			lifecycle(first, "completed")
			select {
			case <-idle:
			case <-time.After(time.Second):
				t.Fatal("first turn did not end")
			}
			if !queued {
				land(second)
			}
			started(second)
			write(`{"type":"assistant","error":"rate_limit","session_id":"` + scriptedSession + `","message":{}}`)
			write(resultOf(second))
			lifecycle(second, "completed")
			select {
			case turn := <-got:
				if turn.RequestID != second {
					t.Fatalf("limited second turn request = %q, want %q", turn.RequestID, second)
				}
			case <-time.After(time.Second):
				t.Fatal("no limited turn")
			}
		})
	}
}

// Managed self-starts do not use Land and consequently have no Busy callback;
// their successful result is nevertheless a real free-ended turn.
func TestReviewerManagedSelfStartEndsIdleWithoutBusy(t *testing.T) {
	c := runtimeController()
	c.managed = true
	var kinds []string
	c.observe = func(kind string, _ error) { kinds = append(kinds, kind) }
	c.readLoop(strings.NewReader(strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"` + runtimeSession + `"}`,
		`{"type":"command_lifecycle","command_uuid":"33333333-3333-4333-8333-333333333333","state":"started","session_id":"` + runtimeSession + `"}`,
		`{"type":"result","is_error":false,"session_id":"` + runtimeSession + `"}`, "",
	}, "\n")))
	var idle, busy int
	for _, kind := range kinds {
		if kind == "idle" {
			idle++
		}
		if kind == "busy" {
			busy++
		}
	}
	if idle != 1 || busy != 0 {
		t.Fatalf("self-start callbacks = %v, want one Idle and no Busy", kinds)
	}
}
