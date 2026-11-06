package claude

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// Turn identity under every legal order of events (AUTORESUME L-11, A-14).
//
// Four turns run one at a time: the prompts A, B and C that Teamup lands, and
// one turn the app starts itself (N), placed at each of the four positions
// among them. A turn is the chain started → result, with a limit frame
// between them on the turns that hit the limit. The chain of all turns is
// strictly sequential. Teamup lands A, B, C in that order, each landing before
// its own turn starts and otherwise at any point: before the turn before it,
// while that turn runs (before or after its limit frame), or in the gap after
// it. All such orders are enumerated, for every turn limited ("all", 245
// orderings) and for each turn limited alone with the others free (550
// orderings in all, the count of an independent enumeration). Each limited
// turn must come out Limited with exactly its own request ID (none for N) and
// exactly its own frames, in order, from its started to its result; a free turn
// must not be Limited.
func TestLimitedTurnIdentityInEveryOrder(t *testing.T) {
	type step struct {
		kind string // "land", "start", "limit", "result"
		turn int    // index in the chain; for "land" the landed prompt's turn
	}
	counts := map[string]int{}
	for position := 0; position < 4; position++ {
		// kinds[i] is the prompt letter landed for turn i, or "N" for the app's own.
		var promptTurn []int // chain index of A, B, C
		kinds := make([]string, 4)
		letter := 0
		for i := range kinds {
			if i == position {
				kinds[i] = "N"
				continue
			}
			kinds[i] = string(rune('A' + letter))
			promptTurn = append(promptTurn, i)
			letter++
		}
		id := func(turn int) string {
			return strings.Repeat(fmt.Sprint(turn+1), 8) + "-1111-4111-8111-111111111111"
		}
		for _, mode := range []string{"all", "only0", "only1", "only2", "only3"} {
			limits := func(turn int) bool { return mode == "all" || mode == fmt.Sprintf("only%d", turn) }
			var chain []step
			for turn := 0; turn < 4; turn++ {
				chain = append(chain, step{"start", turn})
				if limits(turn) {
					chain = append(chain, step{"limit", turn})
				}
				chain = append(chain, step{"result", turn})
			}
			var sequences [][]step
			var walk func(landed, next int, so []step)
			walk = func(landed, next int, so []step) {
				if next == len(chain) && landed == 3 {
					sequences = append(sequences, append([]step(nil), so...))
					return
				}
				if landed < 3 {
					walk(landed+1, next, append(so, step{"land", promptTurn[landed]}))
				}
				if next < len(chain) {
					s := chain[next]
					if s.kind != "start" || kinds[s.turn] == "N" || landed > indexOf(promptTurn, s.turn) {
						walk(landed, next+1, append(so, s))
					}
				}
			}
			walk(0, 0, nil)
			counts[mode] += len(sequences)
			for _, order := range sequences {
				var name strings.Builder
				fmt.Fprintf(&name, "N%d-%s-", position, mode)
				for _, s := range order {
					fmt.Fprintf(&name, "%s%d ", s.kind[:1], s.turn)
				}
				t.Run(strings.TrimSpace(name.String()), func(t *testing.T) {
					t.Parallel()
					var mu sync.Mutex
					var got []LimitedTurn
					p := newPipedClaude(t, func(c *Controller) {
						c.managed = true
						c.limited = func(l LimitedTurn) { mu.Lock(); got = append(got, l); mu.Unlock() }
					})
					// expected accumulates, from the input alone, every frame the app
					// wrote between a turn's started and its result.
					expected := map[int][]string{}
					running := -1
					write := func(frame string) {
						t.Helper()
						if running >= 0 {
							expected[running] = append(expected[running], frame)
						}
						if _, err := p.answers.Write([]byte(frame + "\n")); err != nil {
							t.Fatal(err)
						}
					}
					syncs := 0
					settle := func() {
						t.Helper()
						syncs++
						token := fmt.Sprintf("sync-%d", syncs)
						write(`{"type":"system","subtype":"status","session_id":"` + scriptedSession + `","token":"` + token + `"}`)
						waitFor(t, func() bool {
							p.mu.Lock()
							defer p.mu.Unlock()
							for _, frame := range p.turn.trace.frames {
								if bytes.Contains(frame, []byte(token)) {
									return true
								}
							}
							return false
						})
					}
					assistant := func(turn int, limit bool) string {
						if limit {
							return fmt.Sprintf(`{"type":"assistant","error":"rate_limit","session_id":"%s","message":{"id":"turn-%d"}}`, scriptedSession, turn)
						}
						return fmt.Sprintf(`{"type":"assistant","session_id":"%s","message":{"id":"turn-%d"}}`, scriptedSession, turn)
					}
					for _, s := range order {
						switch s.kind {
						case "land":
							if err := p.Land(context.Background(), id(s.turn), "mail"); err != nil {
								t.Fatal(err)
							}
							p.drain(t)
						case "start":
							command := id(s.turn)
							if kinds[s.turn] == "N" {
								command = "99999999-9999-4999-8999-999999999999"
							}
							running = s.turn
							write(`{"type":"command_lifecycle","command_uuid":"` + command + `","session_id":"` + scriptedSession + `","state":"started"}`)
						case "limit":
							write(assistant(s.turn, true))
						case "result":
							if !limits(s.turn) {
								write(assistant(s.turn, false))
							}
							result := `{"type":"result","session_id":"` + scriptedSession + `","is_error":false}`
							if kinds[s.turn] != "N" {
								result = `{"type":"result","user_message_uuid":"` + id(s.turn) + `","session_id":"` + scriptedSession + `","is_error":false}`
							}
							write(result)
							running = -1
						}
						settle()
					}
					mu.Lock()
					defer mu.Unlock()
					var want []int
					for turn := 0; turn < 4; turn++ {
						if limits(turn) {
							want = append(want, turn)
						}
					}
					if len(got) != len(want) {
						t.Fatalf("%d limited turns, want %d", len(got), len(want))
					}
					for n, turn := range got {
						i := want[n]
						wantID := id(i)
						if kinds[i] == "N" {
							wantID = ""
						}
						if turn.RequestID != wantID {
							t.Fatalf("turn %d names request %q, want %q", i, turn.RequestID, wantID)
						}
						if len(turn.Frames) != len(expected[i]) {
							t.Fatalf("turn %d holds %d frames, want %d", i, len(turn.Frames), len(expected[i]))
						}
						for k, frame := range turn.Frames {
							if string(frame) != expected[i][k] {
								t.Fatalf("turn %d frame %d = %s, want %s", i, k, frame, expected[i][k])
							}
						}
					}
				})
			}
		}
	}
	single := counts["only0"] + counts["only1"] + counts["only2"] + counts["only3"]
	if counts["all"] != 245 || single != 550 {
		t.Fatalf("orderings enumerated: all=%d single=%d, want 245 and 550", counts["all"], single)
	}
}

func indexOf(list []int, value int) int {
	for i, v := range list {
		if v == value {
			return i
		}
	}
	return -1
}

func uuidOf(id string) messageIDField { return messageIDField{present: true, value: &id} }

func TestTurnRecordTransitions(t *testing.T) {
	r := newTurnRecord()
	r.land("a")
	r.land("b")
	if r.started || r.request != "" {
		t.Fatal("a landing began a turn")
	}
	r.add([]byte(`{"type":"x"}`), false)
	r.start("a")
	r.add([]byte(`{"type":"y"}`), true)
	r.land("c")
	r.start("b") // a queued prompt joining the running turn changes nothing
	if r.request != "a" || r.pending["b"] || !r.pending["c"] || !r.streamLimited {
		t.Fatalf("request=%q pending=%v limited=%v", r.request, r.pending, r.streamLimited)
	}
	if end := r.end(uuidOf("a")); end.request != "a" || r.started || len(end.frames) != 2 {
		t.Fatalf("end = %+v started=%v", end, r.started)
	}
	r.start("c")
	if end := r.end(uuidOf("c")); end.request != "c" || end.streamLimited {
		t.Fatalf("queued prompt's turn = %+v", end)
	}
	r.start("native")
	if end := r.end(messageIDField{}); end.request != "" {
		t.Fatalf("a turn the app started itself named %q", end.request)
	}
	// A result naming no prompt of this turn names no request.
	r.land("e")
	r.start("e")
	if end := r.end(messageIDField{}); end.request != "" {
		t.Fatalf("a result without user_message_uuid named %q", end.request)
	}
	r.land("d")
	r.unland("d")
	if r.pending["d"] {
		t.Fatal("a failed write left its prompt pending")
	}
}
