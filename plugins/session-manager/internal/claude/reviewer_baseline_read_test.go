package claude

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReviewerPrelaunchBaselineUnreadableHistory(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	for _, mode := range []string{"first-turn-refuses", "first-turn-free-with-historical-refusal", "app-records-refusal-at-startup"} {
		refuses := mode != "first-turn-free-with-historical-refusal"
		name := mode
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			transcript := filepath.Join(dir, "session.jsonl")
			record := filepath.Join(dir, "record.json")
			if err := os.WriteFile(transcript, []byte(fiveHourRecord(t)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(record, []byte(fiveHourRecord(t)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			appendRecord, atStart := "true", ""
			switch mode {
			case "first-turn-refuses":
				appendRecord = `cat "$REC" >> "$T"`
			case "app-records-refusal-at-startup":
				// The app's own record, written before it says init: after
				// the baseline Launch took before starting it.
				atStart = "cat \"$REC\" >> \"$T\"\n"
			}
			script := filepath.Join(dir, "app.sh")
			body := "#!/bin/sh\nchmod 600 \"$T\"\n" + atStart + "printf '%s\\n' '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"" + scriptedSession + "\"}'\nread line\nid=$(printf '%s' \"$line\" | sed 's/.*\"uuid\":\"\\([^\"]*\\)\".*/\\1/')\n" + appendRecord + "\nprintf '{\"type\":\"result\",\"user_message_uuid\":\"%s\",\"session_id\":\"" + scriptedSession + "\",\"is_error\":false}\\n' \"$id\"\nexec sleep 600\n"
			if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			outcome := make(chan string, 2)
			if err := os.Chmod(transcript, 0); err != nil {
				t.Fatal(err)
			}
			controller, err := Launch(context.Background(), LaunchOptions{
				Executable: script, Directory: dir, ExpectedSessionID: scriptedSession, CloseGrace: 300 * time.Millisecond, Managed: true,
				Environment: []string{"PATH=" + os.Getenv("PATH"), "T=" + transcript, "REC=" + record},
				Transcript:  func(string) string { return transcript },
				Limited:     func(LimitedTurn) { outcome <- "limited" },
				Observe: func(kind string, _ error) {
					if kind == "idle" {
						outcome <- "idle"
					}
				},
			})
			if err != nil {
				return
			} // Refusing launch visibly is acceptable; guessing history is not.
			defer controller.Close(context.Background())
			if err := controller.Land(context.Background(), id, "mail"); err != nil {
				t.Fatal(err)
			}
			want := "idle"
			if refuses {
				want = "limited"
			}
			select {
			case got := <-outcome:
				if got != want {
					t.Fatalf("first turn = %s, want %s", got, want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the turn did not end")
			}
		})
	}
}
