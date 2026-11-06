package claude

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Turn identity under every legal order of events (AUTORESUME L-11, A-14).
//
// Four turns run one at a time: the prompts A, B and C that Teamup lands, and
// one turn the app starts itself (N), placed at each of the four positions
// among them. A landed turn is the app's lifecycle started frame, an optional
// limit frame and its result (which names the prompt); N is the recorded
// app-started shape, driven unchanged from F-STOP native-resume-stdout.jsonl
// lines 22-32 (testdata/native-resume-app-turn.md): task frames and a system
// init, no started marker, a result without user_message_uuid, with the
// synthetic limit frame inserted before the result where the turn is limited. After each result the app writes the prompt's completed
// lifecycle frame, and after each landing its queued frame. The chain of
// turns is strictly sequential. Teamup lands A, B, C in that order, each
// landing before its own turn starts and otherwise at any point: before the
// turn before it, while that turn runs (before or after its limit frame), or
// in the gap after it. All such orders are enumerated, for every turn limited
// ("all", 245 orderings) and for each turn limited alone with the others free
// (550 orderings in all, the count of an independent enumeration). Each
// limited turn must come out Limited with its exact request ID (none for N)
// and exactly the frames written after the previous result up to its own, in
// order; a free turn must not be Limited.
func TestLimitedTurnIdentityInEveryOrder(t *testing.T) {
	// The recorded app-started turn, driven unchanged (testdata/native-resume-app-turn.md).
	native := recording(t, "native-resume-app-turn.jsonl")
	for i := range native {
		native[i] = strings.ReplaceAll(native[i], "6a6a6978-3311-4c17-8972-05a17a43a64a", scriptedSession)
	}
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
		type variant struct{ mode, signal string }
		var variants []variant
		for _, mode := range []string{"all", "only0", "only1", "only2", "only3"} {
			variants = append(variants, variant{mode, "stream"})
		}
		// The limit is also shown the way the app records it: a transcript
		// record only, every record carrying one timestamp.
		variants = append(variants, variant{"all", "transcript"}, variant{"only1", "transcript"})
		for _, v := range variants {
			mode, signal := v.mode, v.signal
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
			if signal == "stream" {
				counts[mode] += len(sequences)
			}
			for _, order := range sequences {
				var name strings.Builder
				fmt.Fprintf(&name, "N%d-%s-%s-", position, mode, signal)
				for _, s := range order {
					fmt.Fprintf(&name, "%s%d ", s.kind[:1], s.turn)
				}
				t.Run(strings.TrimSpace(name.String()), func(t *testing.T) {
					t.Parallel()
					var mu sync.Mutex
					var got []LimitedTurn
					transcript := filepath.Join(t.TempDir(), "session.jsonl")
					if err := os.WriteFile(transcript, nil, 0o600); err != nil {
						t.Fatal(err)
					}
					p := newPipedClaude(t, func(c *Controller) {
						c.managed = true
						c.transcript = func(string) string { return transcript }
						c.limited = func(l LimitedTurn) { mu.Lock(); got = append(got, l); mu.Unlock() }
					})
					// expected accumulates, from the input alone, every frame the app
					// wrote after the previous result (the process's own init first).
					expected := map[int][]string{}
					current := []string{`{"type":"system","subtype":"init","session_id":"` + scriptedSession + `"}`}
					write := func(frame string) {
						t.Helper()
						current = append(current, frame)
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
					record := strings.Replace(fiveHourRecord(t), "2026-10-28T11:05:38.680Z", "2026-11-06T01:37:34.585Z", 1)
					assistant := func(turn int, limit bool) string {
						if limit && signal == "transcript" {
							appendTranscript(t, transcript, record)
						}
						if limit && signal == "stream" {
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
							write(`{"type":"command_lifecycle","command_uuid":"` + id(s.turn) + `","session_id":"` + scriptedSession + `","state":"queued"}`)
						case "start":
							if kinds[s.turn] == "N" {
								for _, frame := range native[:len(native)-1] {
									write(frame)
								}
							} else {
								write(`{"type":"command_lifecycle","command_uuid":"` + id(s.turn) + `","session_id":"` + scriptedSession + `","state":"started"}`)
							}
						case "limit":
							write(assistant(s.turn, true))
						case "result":
							if kinds[s.turn] == "N" {
								write(native[len(native)-1])
								expected[s.turn], current = current, nil
								break
							}
							if !limits(s.turn) {
								write(assistant(s.turn, false))
							}
							result := `{"type":"result","session_id":"` + scriptedSession + `","is_error":false}`
							if kinds[s.turn] != "N" {
								result = `{"type":"result","user_message_uuid":"` + id(s.turn) + `","session_id":"` + scriptedSession + `","is_error":false}`
							}
							write(result)
							expected[s.turn], current = current, nil
							write(`{"type":"command_lifecycle","command_uuid":"` + id(s.turn) + `","session_id":"` + scriptedSession + `","state":"completed"}`)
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
	r.add([]byte(`{"type":"x"}`), false)
	r.add([]byte(`{"type":"y"}`), true)
	r.land("c")
	end := r.end(uuidOf("a"))
	if end.request != "a" || len(end.frames) != 2 || !end.streamLimited || r.pending["a"] || !r.pending["b"] || !r.pending["c"] {
		t.Fatalf("end = %+v pending=%v", end, r.pending)
	}
	// The next turn starts empty, and a result naming a queued prompt names it.
	r.add([]byte(`{"type":"z"}`), false)
	if end := r.end(uuidOf("c")); end.request != "c" || len(end.frames) != 1 || end.streamLimited {
		t.Fatalf("queued prompt's turn = %+v", end)
	}
	// A result without user_message_uuid, or naming no landed prompt, names no request.
	if end := r.end(messageIDField{}); end.request != "" {
		t.Fatalf("a result without user_message_uuid named %q", end.request)
	}
	if end := r.end(uuidOf("never-landed")); end.request != "" {
		t.Fatalf("a result naming no landed prompt named %q", end.request)
	}
	r.land("d")
	r.unland("d")
	if r.pending["d"] {
		t.Fatal("a failed write left its prompt pending")
	}
}
