package claude

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Where the transcript baseline sits against the first turn (AUTORESUME L-10,
// AT-291 review). The baseline is taken before the app runs, so it comes first
// in every order. The first turn is a prompt Teamup lands or one the app starts
// itself; the app writes its refusal record at each point the turn offers (or
// after the result); the transcript may already hold a refusal from an earlier
// process. A second, free turn follows. Every record after the baseline is
// judged for exactly one turn: the first whose end is decided after the record
// was written; history never counts.
func TestFirstTurnRecordAgainstTheBaselineInEveryOrder(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	const second = "22222222-2222-4222-8222-222222222222"
	const result2 = `{"type":"result","user_message_uuid":"` + second + `","session_id":"` + scriptedSession + `","is_error":false}`
	slots := []string{"before-the-prompt", "after-the-prompt", "after-started", "just-before-result", "after-result"}
	for _, kind := range []string{"landed", "app-started"} {
		for slot := range slots {
			for _, history := range []bool{false, true} {
				name := fmt.Sprintf("%s/record-%s/history=%v", kind, slots[slot], history)
				t.Run(name, func(t *testing.T) {
					transcript := filepath.Join(t.TempDir(), "session.jsonl")
					content := `{"type":"user"}` + "\n"
					if history {
						content += fiveHourRecord(t) + "\n"
					}
					if err := os.WriteFile(transcript, []byte(content), 0o600); err != nil {
						t.Fatal(err)
					}
					outcome := make(chan string, 4)
					p := newPipedClaude(t, func(c *Controller) {
						c.managed = true
						c.transcript = func(string) string { return transcript }
						c.baselineTranscript()
						c.limited = func(l LimitedTurn) { outcome <- "limited" }
						c.observe = func(kind string, _ error) {
							if kind == "idle" {
								outcome <- "idle"
							}
						}
					})
					write := func(frame string) {
						t.Helper()
						if _, err := p.answers.Write([]byte(frame + "\n")); err != nil {
							t.Fatal(err)
						}
					}
					record := func(at int) {
						if slot == at {
							appendTranscript(t, transcript, fiveHourRecord(t))
						}
					}
					next := func(what string) string {
						t.Helper()
						select {
						case got := <-outcome:
							return got
						case <-time.After(2 * time.Second):
							t.Fatalf("%s: the turn did not end", what)
							return ""
						}
					}
					record(0)
					if kind == "landed" {
						if err := p.Land(context.Background(), id, "mail"); err != nil {
							t.Fatal(err)
						}
						p.drain(t)
						record(1)
						write(`{"type":"command_lifecycle","command_uuid":"` + id + `","session_id":"` + scriptedSession + `","state":"started"}`)
						record(2)
						record(3)
						write(`{"type":"result","user_message_uuid":"` + id + `","session_id":"` + scriptedSession + `","is_error":false}`)
					} else {
						record(1)
						write(`{"type":"system","subtype":"task_notification","session_id":"` + scriptedSession + `"}`)
						record(2)
						record(3)
						write(`{"type":"result","session_id":"` + scriptedSession + `","is_error":false}`)
					}
					// A record before the result is this turn's; one after it, the next's
					// (the documented late-record limit).
					wantFirst, wantSecond := "idle", "idle"
					if slot < 4 {
						wantFirst = "limited"
					} else {
						wantSecond = "limited"
					}
					if got := next("first turn"); got != wantFirst {
						t.Fatalf("first turn = %s, want %s", got, wantFirst)
					}
					record(4)
					if err := p.Land(context.Background(), second, "mail"); err != nil {
						t.Fatal(err)
					}
					p.drain(t)
					write(result2)
					if got := next("second turn"); got != wantSecond {
						t.Fatalf("second turn = %s, want %s", got, wantSecond)
					}
				})
			}
		}
	}
}
