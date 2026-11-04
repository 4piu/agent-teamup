package claude

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// refusal is a room refusal as the room's API reports it.
type refusal struct {
	status  int
	code    string
	message string
}

func (r refusal) Error() string        { return r.message }
func (r refusal) APIErrorStatus() int  { return r.status }
func (r refusal) APIErrorCode() string { return r.code }

// An idle connector learns of its member's removal when its reattach is refused
// with the room's 403 "removed from the room" answer; it then removes the
// session's record files at once (R-10). Any other 403 leaves them.
func TestRemovedMemberRefusalRemovesTheSessionRecords(t *testing.T) {
	for _, test := range []struct {
		name    string
		cause   error
		removed bool
	}{
		{"removed from the room", refusal{403, "forbidden", "Teamup API returned HTTP 403 (forbidden): This agent was removed from the room."}, true},
		{"another refusal", refusal{403, "forbidden", "Teamup API returned HTTP 403 (forbidden): bootstrap is not allowed"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			submitter := &stuckSubmitter{entered: make(chan context.Context, 2), release: make(chan struct{})}
			driver, err := newFixtureOwnPort(testSessionID, submitter)
			if err != nil {
				t.Fatal(err)
			}
			room := &fencingRoom{deliveryRoom: &deliveryRoom{fakeRoom: *byocRoom(), prompts: seededPrompts()}, fenced: make(chan struct{})}
			factory := &countingFactory{room: room}
			connector, err := newFixtureOwnConnector(context.Background(), testSessionID, factory.build, driver)
			if err != nil {
				t.Fatal(err)
			}
			connector.diagnostics = &lockedLog{}
			t.Cleanup(func() {
				submitter.unblock()
				closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = connector.Close(closeCtx)
				cancel()
			})
			root := t.TempDir()
			directory := eventRecordDirectory(root)
			if err := os.MkdirAll(directory, 0o700); err != nil {
				t.Fatal(err)
			}
			record := filepath.Join(directory, testSessionID+".json")
			if err := os.WriteFile(record, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			connector.mu.Lock()
			connector.recordRoot = root
			connector.mu.Unlock()
			if _, err := connector.readyBYOC(); err != nil {
				t.Fatal(err)
			}
			room.cause = test.cause
			close(room.fenced)
			deadline := time.Now().Add(5 * time.Second)
			for {
				_, statErr := os.Stat(record)
				if (statErr != nil) == test.removed && (test.removed || time.Now().After(deadline.Add(-4*time.Second))) {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("record removed = %v, want %v", statErr != nil, test.removed)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
