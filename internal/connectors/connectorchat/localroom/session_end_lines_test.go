package localroom

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

func lines(room *Room, marker string) []string {
	var found []string
	for _, line := range room.RecentProblems() {
		if strings.Contains(line, marker) {
			found = append(found, line)
		}
	}
	return found
}

// closeRoom closes a room whose session delete notes which diagnostics were
// already written when it arrived.
func closeRoom(t *testing.T) (room *Room, atDelete func() []string, done func()) {
	t.Helper()
	var (
		mu     sync.Mutex
		before []string
	)
	room = testRoom(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodDelete {
			mu.Lock()
			before = room.RecentProblems()
			mu.Unlock()
		}
		return responseWith(http.StatusNoContent, ""), nil
	})})
	return room, func() []string { mu.Lock(); defer mu.Unlock(); return before }, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := room.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

// The connector says why it is exiting before it deletes its room session.
func TestConnectorSaysWhyItIsClosingTheSession(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func() context.Context
		want string
	}{
		{"input ended", func() context.Context {
			input := connectorchat.WatchInput(strings.NewReader(""))
			_, _ = input.Read(make([]byte, 1))
			return context.Background()
		}, "Closing room session 1: the app closed Teamup's input."},
		{"stop signal", func() context.Context {
			connectorchat.RecordSignalForTest(syscall.SIGTERM)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}, "Closing room session 1: asked to stop (SIGTERM)."},
		{"interrupt", func() context.Context {
			connectorchat.RecordSignalForTest(os.Interrupt)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}, "Closing room session 1: asked to stop (SIGINT)."},
		{"connection ended", func() context.Context { return context.Background() },
			"Closing room session 1: the app ended the MCP connection."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			connectorchat.ResetExitReasonForTest()
			t.Cleanup(connectorchat.ResetExitReasonForTest)
			connectorchat.NoteMCPEnd(tc.end(), nil)
			room, atDelete, done := closeRoom(t)
			done()
			got := lines(room, "Closing room session")
			if len(got) != 1 || !strings.HasSuffix(got[0], tc.want) {
				t.Fatalf("lines = %q, want one ending %q", got, tc.want)
			}
			early := 0
			for _, line := range atDelete() {
				if strings.Contains(line, "Closing room session") {
					early++
				}
			}
			if early != 1 {
				t.Fatalf("the line was not written before the session delete: %q", atDelete())
			}
			if len(lines(room, "Stopped serving")) != 0 {
				t.Fatal("a line saying the connector stopped serving, for a connector that was closing")
			}
		})
	}
}

// A close the process didn't choose to make (no end noted) writes no line.
func TestCloseWithoutAnEndedConnectionWritesNoClosingLine(t *testing.T) {
	connectorchat.ResetExitReasonForTest()
	room, _, done := closeRoom(t)
	done()
	if got := lines(room, "Closing room session"); len(got) != 0 {
		t.Fatalf("lines = %q", got)
	}
}

// A connector that stops itself while its process runs says why, once.
func TestConnectorSaysWhyItStoppedServing(t *testing.T) {
	connectorchat.ResetExitReasonForTest()
	t.Cleanup(connectorchat.ResetExitReasonForTest)
	t.Run("replaced", func(t *testing.T) {
		room := testRoom(&http.Client{})
		if err := room.observeEvent(context.Background(), session{generation: 1}, serverEvent{kind: "connection.closed", data: `{"reason":"replaced"}`}); err == nil {
			t.Fatal("a current-generation replaced frame did not stop the connector")
		}
		got := lines(room, "Stopped serving the room")
		want := "Stopped serving the room after session 1: another connection for this member replaced this one."
		if len(got) != 1 || !strings.HasSuffix(got[0], want) {
			t.Fatalf("lines = %q, want one ending %q", got, want)
		}
		room.markFenced(ErrReplaced)
		if len(lines(room, "Stopped serving the room")) != 1 {
			t.Fatal("a second stop wrote a second line")
		}
	})
	t.Run("dismissed", func(t *testing.T) {
		room := testRoom(&http.Client{})
		room.markFenced(ErrMemberDismissed)
		got := lines(room, "Stopped serving the room")
		want := "Stopped serving the room after session 1: " + ErrMemberDismissed.Error() + "."
		if len(got) != 1 || !strings.HasSuffix(got[0], want) {
			t.Fatalf("lines = %q, want one ending %q", got, want)
		}
		connectorchat.NoteMCPEnd(context.Background(), nil)
		done := func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = room.Close(ctx)
		}
		done()
		if len(lines(room, "Closing room session")) != 0 {
			t.Fatal("a connector that had already stopped wrote a closing line too")
		}
	})
}

// A refusal's own wording is kept on one line with one closing stop.
func TestStoppedServingLineKeepsTheRefusalWordingOnOneLine(t *testing.T) {
	for _, tc := range []struct{ cause, want string }{
		{"Teamup was updated. Restart this app to reconnect.", "Teamup was updated. Restart this app to reconnect."},
		{"this conversation moved to /work/a\nb\rc", `this conversation moved to /work/a\nb\rc.`},
	} {
		room := testRoom(&http.Client{})
		room.markFenced(errors.New(tc.cause))
		got := lines(room, "Stopped serving the room")
		want := "Stopped serving the room after session 1: " + tc.want
		if len(got) != 1 || !strings.HasSuffix(got[0], want) || strings.Count(got[0], "\n") != 0 {
			t.Fatalf("lines = %q, want one ending %q", got, want)
		}
	}
}

// A connector that fences its room before it closes (the bridge owners do)
// still says why the process is ending.
func TestFenceThenCloseStillSaysWhyTheProcessEnded(t *testing.T) {
	connectorchat.ResetExitReasonForTest()
	t.Cleanup(connectorchat.ResetExitReasonForTest)
	connectorchat.NoteMCPEnd(context.Background(), nil)
	room, atDelete, done := closeRoom(t)
	room.Fence()
	done()
	got := lines(room, "Closing room session")
	if len(got) != 1 || !strings.HasSuffix(got[0], "Closing room session 1: the app ended the MCP connection.") {
		t.Fatalf("lines = %q", got)
	}
	if len(atDelete()) == 0 {
		t.Fatal("the line was not written before the session delete")
	}
}
