package claude

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A transcript that can't be read at a turn's end is never guessed at
// (AUTORESUME L-10, A-12): the turn has the stream signal alone, the host's
// log names the failure, and the next read starts from the file's end as it
// was then, so the unread refusal is not carried to a later turn.
func TestTranscriptUnreadableOrShorterAtTurnEnd(t *testing.T) {
	const streamLimit = `{"type":"assistant","error":"rate_limit","session_id":"` + scriptedSession + `"}`
	const result = `{"type":"result","session_id":"` + scriptedSession + `","is_error":false}`
	for _, fault := range []string{"unreadable", "shorter"} {
		for _, stream := range []bool{false, true} {
			name := fault
			if stream {
				name += "/stream-limited"
			}
			t.Run(name, func(t *testing.T) {
				transcript := filepath.Join(t.TempDir(), "session.jsonl")
				if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"+`{"type":"user"}`+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				outcome := make(chan string, 4)
				var mu sync.Mutex
				var notes []string
				p := newPipedClaude(t, func(c *Controller) {
					c.managed = true
					c.transcript = func(string) string { return transcript }
					if err := c.baselineTranscript(); err != nil {
						t.Fatal(err)
					}
					record := func(note string) {
						if note != "" {
							mu.Lock()
							notes = append(notes, note)
							mu.Unlock()
						}
					}
					c.limited = func(l LimitedTurn) { record(l.TraceNote); outcome <- "limited" }
					c.idle = func(_, note string) { record(note); outcome <- "idle" }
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
				// Turn 1: the refusal is written, the file can't be judged.
				appendTranscript(t, transcript, fiveHourRecord(t))
				if fault == "unreadable" {
					if err := os.Chmod(transcript, 0); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if stream {
					write(streamLimit)
				}
				write(result)
				want := "idle"
				if stream {
					want = "limited"
				}
				if got := next("turn 1"); got != want {
					t.Fatalf("turn 1 = %s, want %s", got, want)
				}
				mu.Lock()
				got := len(notes)
				mu.Unlock()
				if got != 1 {
					t.Fatalf("trace notes = %d, want 1", got)
				}
				// Turn 2 reads from the end seen then: the old refusal is
				// not counted; a new one is.
				if err := os.Chmod(transcript, 0o600); err != nil {
					t.Fatal(err)
				}
				write(result)
				if got := next("turn 2"); got != "idle" {
					t.Fatalf("turn 2 = %s, want idle (the unread refusal must not move forward)", got)
				}
				appendTranscript(t, transcript, fiveHourRecord(t))
				write(result)
				if got := next("turn 3"); got != "limited" {
					t.Fatalf("turn 3 = %s, want limited", got)
				}
			})
		}
	}
}

// The unreadable-before-launch refusal names the cause and nothing is started.
func TestLaunchRefusedWhenTranscriptUnreadable(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(transcript, 0); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "started")
	script := filepath.Join(dir, "app.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Launch(t.Context(), LaunchOptions{Executable: script, Directory: dir, ExpectedSessionID: scriptedSession, Managed: true, Transcript: func(string) string { return transcript }})
	var unreadable *TranscriptUnreadableError
	if err == nil || !asUnreadable(err, &unreadable) {
		t.Fatalf("Launch error = %v, want a TranscriptUnreadableError", err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("the app was started")
	}
	if !strings.Contains(err.Error(), "couldn't be read") {
		t.Fatalf("error = %v", err)
	}
}

func asUnreadable(err error, target **TranscriptUnreadableError) bool {
	for err != nil {
		if e, ok := err.(*TranscriptUnreadableError); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// An error result whose transcript can't be read keeps its usual handling
// (Error, or Limited with the stream signal) and gains the trace note.
func TestTranscriptUnreadableOnErrorResult(t *testing.T) {
	const streamLimit = `{"type":"assistant","error":"rate_limit","session_id":"` + scriptedSession + `"}`
	const result = `{"type":"result","session_id":"` + scriptedSession + `","is_error":true,"subtype":"error_during_execution"}`
	for _, stream := range []bool{false, true} {
		transcript := filepath.Join(t.TempDir(), "session.jsonl")
		if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		outcome := make(chan string, 2)
		p := newPipedClaude(t, func(c *Controller) {
			c.managed = true
			c.transcript = func(string) string { return transcript }
			if err := c.baselineTranscript(); err != nil {
				t.Fatal(err)
			}
			c.limited = func(l LimitedTurn) { outcome <- "limited:" + l.TraceNote }
			c.failed = func(_ error, _, note string) { outcome <- "error:" + note }
			c.idle = func(_, note string) { outcome <- "idle:" + note }
			c.observe = func(kind string, _ error) { outcome <- kind + ":" }
		})
		if err := os.Chmod(transcript, 0); err != nil {
			t.Fatal(err)
		}
		if stream {
			p.answers.Write([]byte(streamLimit + "\n"))
		}
		p.answers.Write([]byte(result + "\n"))
		kind := "error"
		if stream {
			kind = "limited"
		}
		select {
		case got := <-outcome:
			if !strings.HasPrefix(got, kind+":the conversation file couldn't be judged") {
				t.Fatalf("stream=%v: got %q, want %s with the note", stream, got, kind)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the turn did not end")
		}
	}
}

// A transcript that was seen and is gone is shorter than the last end; a
// missing one with nothing read before is the initial no-file case.
func TestTranscriptMissingAgainstTheLastEnd(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone.jsonl")
	if scan := scanTranscript(missing, 0); !scan.ok || scan.err != nil || scan.boundary != 0 {
		t.Fatalf("missing from 0 = %+v, want empty and judged", scan)
	}
	scan := scanTranscript(missing, 42)
	if !scan.ok || scan.boundary != 0 || !errors.Is(scan.err, errTranscriptShrank) {
		t.Fatalf("missing from 42 = %+v, want shorter than the last end", scan)
	}
}
