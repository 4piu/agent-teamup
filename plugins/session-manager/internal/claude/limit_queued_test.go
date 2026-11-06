package claude

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// The next admitted prompt must not overwrite the active queued turn's identity.
func TestReviewerQueuedTurnRetainsIdentityWhenNextPromptLands(t *testing.T) {
	for _, next := range []string{"none", "before-start", "after-start"} {
		t.Run(next, func(t *testing.T) {
			const a = "11111111-1111-4111-8111-111111111111"
			const b = "22222222-2222-4222-8222-222222222222"
			const c = "33333333-3333-4333-8333-333333333333"
			got := make(chan LimitedTurn, 1)
			idle := make(chan struct{}, 2)
			taken := make(chan string, 3)
			p := newPipedClaude(t, func(c *Controller) {
				c.managed = true
				c.limited = func(turn LimitedTurn) { got <- turn }
				c.taken = func(id string) { taken <- id }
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
				t.Helper()
				write(fmt.Sprintf(`{"type":"command_lifecycle","command_uuid":%q,"session_id":%q,"state":"started"}`, id, scriptedSession))
				select {
				case actual := <-taken:
					if actual != id {
						t.Fatalf("taken=%q want=%q", actual, id)
					}
				case <-time.After(time.Second):
					t.Fatal("no Taken")
				}
			}
			resultOf := func(id string) string {
				return `{"type":"result","user_message_uuid":"` + id + `","session_id":"` + scriptedSession + `","is_error":false}`
			}
			land(a)
			started(a)
			land(b)
			write(resultOf(a))
			lifecycle(a, "completed")
			select {
			case <-idle:
			case <-time.After(time.Second):
				t.Fatal("A did not finish")
			}
			if next == "before-start" {
				land(c)
			}
			started(b)
			if next == "after-start" {
				land(c)
			}
			write(`{"type":"assistant","error":"rate_limit","session_id":"` + scriptedSession + `","message":{}}`)
			write(resultOf(b))
			lifecycle(b, "completed")
			select {
			case turn := <-got:
				if turn.RequestID != b {
					t.Fatalf("limited B request = %q, want %q (next C = %s)", turn.RequestID, b, next)
				}
			case <-time.After(time.Second):
				t.Fatal("no Limited")
			}
		})
	}
}
