package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/google/jsonschema-go/jsonschema"
)

// In this fake, old->new applies once; already-new is a no-op 204.
// Its counter measures applied subject transitions, not HTTP attempts.
type fakeRebindRoom struct {
	subject           string
	applied, requests int
	body              []byte
	lostAnswer        bool
}

func (room *fakeRebindRoom) send(_ context.Context, route string, body json.RawMessage) error {
	room.requests++
	if route != "PUT /v1/hosts/self/workers/mem_0123456789abcdefghjkmnpqrs" {
		return errors.New("changed route")
	}
	if room.body == nil {
		room.body = append([]byte(nil), body...)
	}
	if !bytes.Equal(room.body, body) {
		return errors.New("changed request")
	}
	var report struct {
		Rebind struct {
			CommandID string               `json:"command_id"`
			Subject   teamup.WorkerSubject `json:"subject"`
		} `json:"rebind"`
	}
	if err := json.Unmarshal(body, &report); err != nil {
		return err
	}
	if report.Rebind.CommandID != "cmd_0123456789abcdefghjkmnpqrs" {
		return &teamup.ResponseError{Status: 409, Code: "rebind_invalid"}
	}
	if room.subject == "old" {
		room.subject = report.Rebind.Subject.Value
		room.applied++
	} else if room.subject != report.Rebind.Subject.Value {
		return &teamup.ResponseError{Status: 409, Code: "subject_conflict"}
	}
	if room.lostAnswer {
		room.lostAnswer = false
		return errors.New("answer lost")
	}
	return nil
}

var testRebindBody = json.RawMessage(`{ "adapter":"claude-stream-json", "state":"starting", "sub_state":null,"reason":null,"model":null,"effort":null,"context":null,"autocompact":null,"limits":[],"resumes_at":null,"reason_detail":null,"recovering_since":null,"app_process":null,"background_tasks":0,"rebind":{"command_id":"cmd_0123456789abcdefghjkmnpqrs","subject":{"namespace":"claude","value":"new"}} }`)

func TestRoomCommitCrashAndLostAnswerOracle(t *testing.T) {
	// Use the real pinned report shape for the fake-room crash oracle.
	encoded, err := os.ReadFile("../teamup/testdata/worker_report.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(encoded, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	var body any
	if err := json.Unmarshal(testRebindBody, &body); err != nil {
		t.Fatal(err)
	}
	if err := resolved.Validate(body); err != nil {
		t.Fatal(err)
	}
	for _, point := range []string{"before_send", "after_2xx_before_write", "after_committed_write", "lost_answer"} {
		t.Run(point, func(t *testing.T) {
			room := &fakeRebindRoom{subject: "old", lostAnswer: point == "lost_answer"}
			durable := roomCommit{State: "none"}
			crashed := false
			crash := errors.New("simulated host crash")
			persist := func(next roomCommit) error {
				if !crashed && point == "after_2xx_before_write" && next.State == "committed" {
					crashed = true
					panic(crash)
				}
				durable = cloneRoomCommit(next)
				if !crashed && ((point == "before_send" && next.State == "in_flight") || (point == "after_committed_write" && next.State == "committed")) {
					crashed = true
					panic(crash)
				}
				return nil
			}
			func() {
				defer func() {
					if value := recover(); value != nil && value != crash {
						panic(value)
					}
				}()
				prepared, err := prepareRoomCommit("PUT /v1/hosts/self/workers/mem_0123456789abcdefghjkmnpqrs", testRebindBody, persist)
				if err != nil {
					t.Fatal(err)
				}
				decision, err := resolveRoomCommit(context.Background(), prepared, persist, room.send)
				if point == "lost_answer" && (decision != roomCommitPending || err == nil || durable.State != "in_flight") {
					t.Fatalf("lost answer decision=%v error=%v durable=%+v", decision, err, durable)
				}
			}()
			if point == "before_send" && room.requests != 0 {
				t.Fatal("sent before persisted in_flight")
			}
			// Restart reloads only durable state, never the interrupted call's locals.
			decision, err := resolveRoomCommit(context.Background(), cloneRoomCommit(durable), persist, room.send)
			if err != nil || decision != roomCommitFinish || durable.State != "committed" || room.subject != "new" || room.applied != 1 {
				t.Fatalf("decision=%v error=%v durable=%+v room=%+v", decision, err, durable, room)
			}
			wantRequests := 2
			if point == "before_send" || point == "after_committed_write" {
				wantRequests = 1
			}
			if room.requests != wantRequests {
				t.Fatalf("requests=%d want %d", room.requests, wantRequests)
			}
		})
	}
}

func TestRoomCommitRefusalVersusUnavailable(t *testing.T) {
	for _, row := range []struct {
		err  error
		want roomCommitDecision
	}{
		{&teamup.ResponseError{Status: 409, Code: "subject_conflict"}, roomCommitUndo},
		{&teamup.ResponseError{Status: 403, Code: "not_a_host"}, roomCommitUndo},
		{&teamup.ResponseError{Status: 503}, roomCommitPending},
		{errors.New("room unavailable"), roomCommitPending},
	} {
		durable := roomCommit{State: "in_flight", Route: "PUT /v1/hosts/self/workers/mem_0123456789abcdefghjkmnpqrs", Request: append(json.RawMessage(nil), testRebindBody...)}
		writes := 0
		persist := func(roomCommit) error { writes++; return nil }
		decision, err := resolveRoomCommit(context.Background(), durable, persist, func(context.Context, string, json.RawMessage) error { return row.err })
		if decision != row.want || !errors.Is(err, row.err) || writes != 0 || durable.State != "in_flight" {
			t.Fatalf("decision=%v error=%v writes=%d durable=%+v", decision, err, writes, durable)
		}
	}
}

func TestRoomCommitBeforeCommitWriteFailureAndReplay(t *testing.T) {
	room := &fakeRebindRoom{subject: "old"}
	writeErr := errors.New("disk unavailable")
	if _, err := prepareRoomCommit("PUT /v1/hosts/self/workers/mem_0123456789abcdefghjkmnpqrs", testRebindBody, func(roomCommit) error { return writeErr }); !errors.Is(err, writeErr) {
		t.Fatalf("prepare error=%v", err)
	}
	if room.requests != 0 {
		t.Fatal("send despite failed write")
	}
	before := roomCommit{State: "none"}
	decision, err := resolveRoomCommit(context.Background(), before, func(roomCommit) error { t.Fatal("write on uncommitted restart"); return nil }, room.send)
	if err != nil || decision != roomCommitUndo || room.requests != 0 {
		t.Fatalf("none restart decision=%v error=%v", decision, err)
	}
	saved, err := prepareRoomCommit("PUT /v1/hosts/self/workers/mem_0123456789abcdefghjkmnpqrs", testRebindBody, func(roomCommit) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	decision, err = resolveRoomCommit(context.Background(), saved, func(roomCommit) error { return writeErr }, room.send)
	if decision != roomCommitPending || !errors.Is(err, writeErr) || saved.State != "in_flight" || room.applied != 1 {
		t.Fatalf("decision=%v error=%v saved=%+v room=%+v", decision, err, saved, room)
	}
	decision, err = resolveRoomCommit(context.Background(), saved, func(roomCommit) error { return nil }, room.send)
	if decision != roomCommitFinish || err != nil || room.applied != 1 {
		t.Fatalf("replay decision=%v error=%v room=%+v", decision, err, room)
	}
}
