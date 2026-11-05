package connectortest

import (
	"errors"
	"strings"
	"testing"
)

// INPUTCHECK (AT-189, implementation/2026-11-05-inputcheck-tool-inputs-checked-first-
// contract-claude.md A-1 and A-2): the matrix of tool inputs every route is run
// through. A route's test supplies a harness that calls one tool and reports the
// refusal text and how many times the route took a room.

const (
	// MessageID and MemberID are well-formed full IDs (canonical zero IDs) that exist nowhere.
	MessageID = "msg_00000000000000000000000000"
	MemberID  = "mem_00000000000000000000000000"
	ChannelID = "chn_00000000000000000000000000"
)

// ErrRoomTaken is what a counting room factory returns after it counts, so a
// call that is accepted ends there.
var ErrRoomTaken = errors.New("inputcheck: the test room was taken")

// Cell is one tool call.
type Cell struct {
	Name string
	Tool string
	Args string
	// Field is the text a refusal must contain: the name of the field.
	Field string
}

func send(extra string) string {
	return `{"idempotency_key":"inputcheck-1","channel_id":"` + ChannelID + `","recipient_member_ids":["` + MemberID + `"],"text":"hello"` + extra + `}`
}

// Refused cells: each is refused by the tool's own check, before any room is
// taken (I-1), with a message naming the field.
var Refused = []Cell{
	{"send bad idempotency key", "send", strings.Replace(send(""), "inputcheck-1", "bad key!", 1), "idempotency_key"},
	{"send bad format", "send", send(`,"format":"text/html"`), "format"},
	{"send relative attachment", "send", send(`,"attachment_paths":["relative/file.txt"]`), "attachment"},
	{"send missing attachment", "send", send(`,"attachment_paths":["/nonexistent-teamup-inputcheck/missing.txt"]`), "attachment"},
	{"history limit 0", "history", `{"limit":0}`, "limit"},
	{"history limit 101", "history", `{"limit":101}`, "limit"},
	{"history limit -1", "history", `{"limit":-1}`, "limit"},
	{"inbox limit 0", "inbox", `{"limit":0}`, "limit"},
	{"question_batches limit 0", "question_batches", `{"limit":0}`, "limit"},
	{"worker_history limit 0", "worker_history", `{"member_id":"` + MemberID + `","limit":0}`, "limit"},
	{"question_batch_submit no answers", "question_batch_submit", `{"message_id":"` + MessageID + `","answers":[],"idempotency_key":"inputcheck-2"}`, "answers"},
	{"message bad id", "message", `{"id":"abc"}`, "id"},
	{"history unknown field", "history", `{"limit":5,"bogus":1}`, "bogus"},
}

// Accepted cells: valid inputs and an omitted limit reach the room once (I-3).
var Accepted = []Cell{
	{Name: "send", Tool: "send", Args: send("")},
	{Name: "history omitted limit", Tool: "history", Args: `{}`},
	{Name: "history limit 5", Tool: "history", Args: `{"limit":5}`},
	{Name: "inbox omitted limit", Tool: "inbox", Args: `{}`},
	{Name: "question_batches omitted limit", Tool: "question_batches", Args: `{}`},
	{Name: "worker_history omitted limit", Tool: "worker_history", Args: `{"member_id":"` + MemberID + `"}`},
	{Name: "message", Tool: "message", Args: `{"id":"` + MessageID + `"}`},
}

// Call runs one cell on a route: the refusal text ("" when the call was not
// refused by a check) and the number of times the route took a room.
type Call func(t *testing.T, cell Cell) (refusal string, acquisitions int)

// RunMatrix runs both matrices on one route. Cells a route does not carry are
// skipped by the caller returning acquisitions = -1.
func RunMatrix(t *testing.T, call Call) {
	t.Helper()
	t.Run("refused before the room", func(t *testing.T) {
		for _, cell := range Refused {
			cell := cell
			t.Run(cell.Name, func(t *testing.T) {
				refusal, taken := call(t, cell)
				if taken < 0 {
					t.Skip("the route does not carry this tool")
				}
				if taken != 0 {
					t.Errorf("a room was taken %d time(s) before the input was refused; refusal=%q", taken, refusal)
				}
				if !strings.Contains(refusal, cell.Field) {
					t.Errorf("want a refusal naming %q, got %q", cell.Field, refusal)
				}
			})
		}
	})
	t.Run("accepted reaches the room once", func(t *testing.T) {
		for _, cell := range Accepted {
			cell := cell
			t.Run(cell.Name, func(t *testing.T) {
				refusal, taken := call(t, cell)
				if taken < 0 {
					t.Skip("the route does not carry this tool")
				}
				if taken != 1 {
					t.Errorf("want the room taken once, got %d; refusal=%q", taken, refusal)
				}
			})
		}
	})
}
