//go:build linux

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A resumed Claude turn that replays the original join key is invisible to
// the room's join state (a replay writes nothing), so the trace must catch it.
func TestClaudeStreamTraceCatchesAReplayedJoin(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"11111111-1111-4111-8111-111111111111"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"joining"},{"type":"tool_use","id":"toolu_1","name":"mcp__teamup__join","input":{"idempotency_key":"join-1"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_2","name":"mcp__teamup__send"}]}}`,
		`{"type":"result","subtype":"success","result":"done\nCLAUDE_OK","session_id":"11111111-1111-4111-8111-111111111111"}`,
	}, "\n")
	run, err := parseClaudeStream([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	if run.SessionID != "11111111-1111-4111-8111-111111111111" || !finalLineIs(run.Result, "CLAUDE_OK") {
		t.Fatalf("parsed run = %+v", run)
	}
	if countTool(run.Tools, "mcp__teamup__join") != 1 || countTool(run.Tools, "mcp__teamup__send") != 1 {
		t.Fatalf("tool calls = %v", run.Tools)
	}
	if _, err := parseClaudeStream([]byte(`{"type":"assistant","message":{"content":[]}}`)); err == nil {
		t.Fatal("a stream without a result event was accepted")
	}
}

func TestOpenCodeTraceCountsOnlyToolUseEvents(t *testing.T) {
	const session = "ses_0123456789abcdefghijklmnop"
	stream := strings.Join([]string{
		`{"type":"step_start","timestamp":1,"sessionID":"` + session + `","part":{"type":"step-start"}}`,
		`{"type":"tool_use","timestamp":2,"sessionID":"` + session + `","part":{"type":"tool","id":"t1","tool":"teamup_join","state":{"status":"completed","input":{"idempotency_key":"open-code-live-join"}}}}`,
		// Decoys: prose exactly equal to a tool name, and an unrelated tool
		// whose input names the join tool, are not calls.
		`{"type":"text","timestamp":3,"sessionID":"` + session + `","part":{"type":"text","text":"teamup_status"}}`,
		`{"type":"tool_use","timestamp":4,"sessionID":"` + session + `","part":{"type":"tool","id":"t2","tool":"bash","state":{"status":"completed","input":{"command":"echo teamup_join"}}}}`,
		`{"type":"tool_use","timestamp":5,"sessionID":"` + session + `","part":{"type":"tool","id":"t3","tool":"teamup_status","state":{"status":"completed"}}}`,
	}, "\n")
	trace, err := parseOpenCodeTrace([]byte(stream))
	if err != nil {
		t.Fatal(err)
	}
	if trace.teamupCalls("join") != 1 || trace.teamupCalls("status") != 1 || len(trace.Sessions) != 1 || trace.Sessions[0] != session {
		t.Fatalf("trace = %+v", trace)
	}
	// A replayed join (same key) is a second join call in the trace.
	replay := stream + "\n" + `{"type":"tool_use","timestamp":6,"sessionID":"` + session + `","part":{"type":"tool","id":"t4","tool":"teamup_join","state":{"status":"completed","input":{"idempotency_key":"open-code-live-join"}}}}`
	if trace, err := parseOpenCodeTrace([]byte(replay)); err != nil || trace.teamupCalls("join") != 2 {
		t.Fatalf("replayed join = %+v, %v", trace, err)
	}
	for name, bad := range map[string]string{
		"malformed line":        stream + "\nnot json",
		"truncated event":       stream + "\n" + `{"type":"tool_use","timestamp":7,"sessionID":"` + session + `","part":{"type":"tool","tool":"teamup_`,
		"tool_use without part": `{"type":"tool_use","timestamp":1,"sessionID":"` + session + `"}`,
		"empty stream":          "",
	} {
		if _, err := parseOpenCodeTrace([]byte(bad)); err == nil {
			t.Fatalf("%s was accepted as evidence", name)
		}
	}
}

// The consumption oracle accepts only an attributed reply to the exact pushed
// message: a queued message with no reply, a reply from someone else, or a
// reply to a different message all fail.
func TestConsumptionOracleRequiresTheAttributedReply(t *testing.T) {
	probe := "msg_probe"
	reply := func(sender, replyTo string) string {
		return `{"id":"msg_r","sender_member_id":"` + sender + `","channel_id":"chn_g","recipient_member_ids":["mem_h"],"reply_to_message_id":"` + replyTo + `","content":{"text":"CLAUDE_NATIVE_CONSUMED"}}`
	}
	queued := `{"id":"msg_probe","sender_member_id":"mem_h","channel_id":"chn_g","recipient_member_ids":["mem_a"],"content":{"text":"probe"}}`
	for name, history := range map[string]string{
		"queue only":     `{"messages":[` + queued + `]}`,
		"wrong sender":   `{"messages":[` + queued + `,` + reply("mem_other", probe) + `]}`,
		"wrong reply-to": `{"messages":[` + queued + `,` + reply("mem_a", "msg_other") + `]}`,
	} {
		if _, err := findLiveMessage([]byte(history), "CLAUDE_NATIVE_CONSUMED", "mem_a", "chn_g", []string{"mem_h"}, &probe); err == nil {
			t.Fatalf("%s was accepted as consumption", name)
		}
	}
	good := `{"messages":[` + queued + `,` + reply("mem_a", probe) + `]}`
	if _, err := findLiveMessage([]byte(good), "CLAUDE_NATIVE_CONSUMED", "mem_a", "chn_g", []string{"mem_h"}, &probe); err != nil {
		t.Fatalf("the attributed reply was rejected: %v", err)
	}
}

func TestRunBoundedKeepsPartialOutputAndStopsAHang(t *testing.T) {
	output, err := runBounded(5*time.Second, "", nil, "sh", "-c", "echo partial-output; exit 3")
	if err == nil || !strings.Contains(string(output), "partial-output") {
		t.Fatalf("partial output plus failure = %q, %v", output, err)
	}
	started := time.Now()
	if _, err := runBounded(300*time.Millisecond, "", nil, "sleep", "30"); err == nil {
		t.Fatal("a hung command reported success")
	}
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Fatalf("a hung command held the caller for %v", elapsed)
	}
}

func TestOwnedDeleteOutcome(t *testing.T) {
	for _, status := range []int{204, 404} {
		if err := ownedDeleteError("session", status); err != nil {
			t.Fatalf("status %d: %v", status, err)
		}
	}
	for _, status := range []int{0, 200, 409, 500} {
		if err := ownedDeleteError("second session", status); err == nil {
			t.Fatalf("a failed DELETE (status %d) counted as cleaned up", status)
		}
	}
}

func TestRetainScratchSurvivesRemoveAll(t *testing.T) {
	root := filepath.Join(t.TempDir(), "scratch")
	if err := os.MkdirAll(filepath.Join(root, "evidence"), 0o700); err != nil {
		t.Fatal(err)
	}
	retained, err := retainScratch(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(retained, "evidence")); err != nil {
		t.Fatalf("retained scratch lost its evidence: %v", err)
	}
	if again, err := retainScratch(root); err != nil || again != retained {
		t.Fatalf("retaining a gone root = %q, %v", again, err)
	}
}

func TestOpenCodeTraceRejectsUnknownEventTypes(t *testing.T) {
	future := `{"type":"future_tool_call","timestamp":1,"sessionID":"ses_0123456789abcdefghijklmnop","part":{"type":"tool","tool":"teamup_join"}}`
	if _, err := parseOpenCodeTrace([]byte(future)); err == nil {
		t.Fatal("an unknown event type was accepted, so it could hide a join")
	}
}

func TestCleanupSessionsSurviveAStrictParseFailure(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"step_start","timestamp":1,"sessionID":"ses_aaaaaaaaaaaaaaaaaaaaaaaa","part":{"type":"step-start"}}`,
		`not json`,
		`{"type":"future_event","timestamp":2,"sessionID":"ses_bbbbbbbbbbbbbbbbbbbbbbbb"}`,
	}, "\n")
	if _, err := parseOpenCodeTrace([]byte(stream)); err == nil {
		t.Fatal("the strict parser accepted a broken stream")
	}
	ids := openCodeSessionsForCleanup([]byte(stream))
	if len(ids) != 2 || ids[0] != "ses_aaaaaaaaaaaaaaaaaaaaaaaa" || ids[1] != "ses_bbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("cleanup sessions after a bad line = %v", ids)
	}
}

func TestCleanupStepsAllRunAfterAFailure(t *testing.T) {
	ran := []int{}
	errs := runCleanupSteps(
		func() error { ran = append(ran, 1); return errors.New("first failed") },
		func() error { ran = append(ran, 2); return nil },
		func() error { ran = append(ran, 3); return errors.New("third failed") },
	)
	if len(ran) != 3 || len(errs) != 2 {
		t.Fatalf("ran=%v errs=%v", ran, errs)
	}
}

func TestClaudePurgeFoundNothingOnlyOnACompletedExit(t *testing.T) {
	output, err := runBounded(5*time.Second, "", nil, "sh", "-c", "echo 'No Claude Code project data found for /x under /home/test/.claude.'; exit 1")
	if !claudePurgeFoundNothing("/x", output, err) {
		t.Fatalf("the completed diagnostic exit was not recognized: %q, %v", output, err)
	}
	// The diagnostic followed by a hang is a killed purge, not a clean one.
	output, err = runBounded(300*time.Millisecond, "", nil, "sh", "-c", "echo 'No Claude Code project data found for /x under /home/test/.claude.'; exec sleep 30")
	if claudePurgeFoundNothing("/x", output, err) {
		t.Fatalf("a killed purge counted as finding nothing: %q, %v", output, err)
	}
	if claudePurgeFoundNothing("/x", []byte("No Claude Code project data found for /x under /home/test/.claude."), nil) {
		t.Fatal("a successful purge is not the found-nothing case")
	}
	output, err = runBounded(5*time.Second, "", nil, "sh", "-c", "echo 'some other failure'; exit 1")
	if claudePurgeFoundNothing("/x", output, err) {
		t.Fatal("an unrelated failure counted as finding nothing")
	}
	output, err = runBounded(5*time.Second, "", nil, "sh", "-c", "echo 'No Claude Code project data found for /x under /home/test/.claude.'; exit 2")
	if claudePurgeFoundNothing("/x", output, err) {
		t.Fatal("an unexpected exit code counted as finding nothing")
	}
	output, err = runBounded(5*time.Second, "", nil, "sh", "-c", "echo 'No Claude Code project data found for /x under /home/test/.claude.'; echo 'cleanup failed'; exit 1")
	if claudePurgeFoundNothing("/x", output, err) {
		t.Fatal("an additional error counted as finding nothing")
	}
}

// A trusted folder holds the owner's own files: a run claims only a fresh
// path inside it, and never adopts an existing one.
func TestClaimFreshDirRefusesAnExistingFolder(t *testing.T) {
	trusted := t.TempDir()
	fresh := filepath.Join(trusted, "run-1")
	if err := claimFreshDir(fresh); err != nil {
		t.Fatalf("fresh path: %v", err)
	}
	if info, err := os.Stat(fresh); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("claimed folder = %v, %v", info, err)
	}
	existing := filepath.Join(trusted, "owner-files")
	if err := os.MkdirAll(existing, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(existing, "keep.txt"), []byte("owner"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := claimFreshDir(existing); err == nil {
		t.Fatal("an existing folder was claimed as owned")
	}
	if _, err := os.Stat(filepath.Join(existing, "keep.txt")); err != nil {
		t.Fatalf("refusing an existing folder disturbed it: %v", err)
	}
}

func TestFinishOwnedRunKeepsAFailedRunAndRemovesAPassedOne(t *testing.T) {
	trusted := t.TempDir()
	sibling := filepath.Join(trusted, "owner-files")
	failed := filepath.Join(trusted, "run-failed")
	passed := filepath.Join(trusted, "run-passed")
	for _, dir := range []string{sibling, filepath.Join(failed, "evidence"), filepath.Join(passed, "evidence")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if kept, err := finishOwnedRun(failed, true); err != nil || !kept {
		t.Fatalf("failed run: kept=%v err=%v", kept, err)
	}
	if _, err := os.Stat(filepath.Join(failed, "evidence")); err != nil {
		t.Fatalf("a failed run lost its evidence: %v", err)
	}
	if kept, err := finishOwnedRun(passed, false); err != nil || kept {
		t.Fatalf("passed run: kept=%v err=%v", kept, err)
	}
	if _, err := os.Stat(passed); !os.IsNotExist(err) {
		t.Fatalf("a passed run was not removed: %v", err)
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatalf("removing the run touched the trusted folder: %v", err)
	}
}

func TestReadJoinedMembersBeforeTheRoomExists(t *testing.T) {
	if members := readJoinedMembers(t, t.TempDir(), "claude"); len(members) != 0 {
		t.Fatalf("members of a room with no database = %+v", members)
	}
}

// OpenCode 2.0.22 runs plugin tools inside its code-mode execute tool; the
// nested call list is the evidence, and an incomplete list is rejected.
func TestOpenCodeTraceCountsCallsNestedInExecute(t *testing.T) {
	const session = "ses_0123456789abcdefghijklmnop"
	execute := func(state string) string {
		return `{"type":"tool_use","timestamp":2,"sessionID":"` + session + `","part":{"type":"tool","id":"c1","tool":"execute","state":` + state + `}}`
	}
	nested := execute(`{"status":"completed","input":{"code":"await tools.teamup.join({}); await tools.teamup.status()"},"metadata":{"metadata":{"toolCalls":[{"tool":"teamup.join","status":"completed"},{"tool":"teamup.status","status":"completed"}],"error":false,"truncated":false}}}`)
	trace, err := parseOpenCodeTrace([]byte(nested))
	if err != nil || trace.teamupCalls("join") != 1 || trace.teamupCalls("status") != 1 {
		t.Fatalf("nested calls = %+v, %v", trace, err)
	}
	// Code text naming a tool is not a call; only the recorded list counts.
	if trace, err := parseOpenCodeTrace([]byte(execute(`{"status":"completed","input":{"code":"// tools.teamup.join"},"metadata":{"metadata":{"toolCalls":[],"truncated":false}}}`))); err != nil || trace.teamupCalls("join") != 0 {
		t.Fatalf("code text counted as a call: %+v, %v", trace, err)
	}
	for name, state := range map[string]string{
		"no metadata":    `{"status":"completed","input":{"code":"x"}}`,
		"no toolCalls":   `{"status":"completed","metadata":{"metadata":{"truncated":false}}}`,
		"truncated list": `{"status":"completed","metadata":{"metadata":{"toolCalls":[],"truncated":true}}}`,
		"unnamed call":   `{"status":"completed","metadata":{"metadata":{"toolCalls":[{"status":"completed"}],"truncated":false}}}`,
	} {
		if _, err := parseOpenCodeTrace([]byte(execute(state))); err == nil {
			t.Fatalf("%s was accepted as evidence", name)
		}
	}
}

func TestSummarizeOpenCodeEventsShowsNestedCalls(t *testing.T) {
	stream := `{"type":"tool_use","timestamp":7,"sessionID":"ses_x","part":{"tool":"execute","state":{"status":"completed","output":"ok","metadata":{"metadata":{"toolCalls":[{"tool":"teamup.join","status":"completed"}]}}}}}` + "\nnot json\n" +
		`{"type":"error","timestamp":8,"error":{"type":"provider.no-route"}}`
	summary := summarizeOpenCodeEvents([]byte(stream))
	for _, want := range []string{"7 tool_use execute completed [teamup.join:completed]", "[undecodable 8 bytes]", "8 error {\"type\":\"provider.no-route\"}"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary lacks %q:\n%s", want, summary)
		}
	}
}

// Only a retained receipt for an applied native steer establishes steer
// application; a queue route for a priority input, an unknown outcome, or a
// missing receipt cannot.
func TestAppliedSteerReceiptRejectsQueueRoutes(t *testing.T) {
	for _, good := range []string{
		`{"outcome":"succeeded","boundary":"steered","native_correlation":"msg_teamup_1","priority_result":{"action":"steer","outcome":"applied"}}`,
		`{"outcome":"succeeded","boundary":"interrupted_and_accepted","native_correlation":"msg_teamup_1","priority_result":{"action":"interrupt","outcome":"applied"}}`,
	} {
		if err := checkAppliedSteerReceipt([]byte(good)); err != nil {
			t.Fatalf("applied steer rejected: %v", err)
		}
	}
	for name, bad := range map[string]string{
		"queued priority":    `{"outcome":"succeeded","boundary":"native_queue","native_correlation":"msg_teamup_1","priority_result":{"action":"none","outcome":"not_attempted"}}`,
		"steer not applied":  `{"outcome":"succeeded","boundary":"native_queue","native_correlation":"msg_teamup_1","priority_result":{"action":"steer","outcome":"not_applied"}}`,
		"unknown steer":      `{"outcome":"outcome_unknown","boundary":"unknown","native_correlation":"msg_teamup_1","priority_result":{"action":"steer","outcome":"unknown"}}`,
		"no correlation":     `{"outcome":"succeeded","boundary":"steered","priority_result":{"action":"steer","outcome":"applied"}}`,
		"mismatched action":  `{"outcome":"succeeded","boundary":"steered","native_correlation":"msg_teamup_1","priority_result":{"action":"interrupt","outcome":"applied"}}`,
		"no priority result": `{"outcome":"succeeded","boundary":"steered","native_correlation":"msg_teamup_1"}`,
		"missing receipt":    ``,
		"malformed receipt":  `{"outcome":`,
	} {
		if err := checkAppliedSteerReceipt([]byte(bad)); err == nil {
			t.Fatalf("%s established steer application", name)
		}
	}
}

// A created session is admitted to cleanup before its model is checked, so
// a wrong model, a failed GET, or a create error that still names a session
// never leaks it; an ambiguous create without an ID reports unknown
// ownership, while a definite rejection does not.
func TestCreateOwnedSessionOwnsBeforeChecking(t *testing.T) {
	for name, outcome := range map[string]struct {
		createErr, checkErr error
		id                  string
	}{
		"wrong model":          {checkErr: errors.New("model mismatch"), id: "ses_a"},
		"GET failure":          {checkErr: errors.New("connection refused"), id: "ses_b"},
		"create error with id": {createErr: errors.New("status 500"), id: "ses_c"},
	} {
		var owned []string
		checked := false
		_, err := createOwnedSession(func() (string, error) { return outcome.id, outcome.createErr },
			func(id string) { owned = append(owned, id) },
			func(error) { t.Fatalf("%s: a create with an ID reported unknown ownership", name) },
			func(id string) error {
				if len(owned) != 1 || owned[0] != id {
					t.Fatalf("%s: checked %s before owning it (owned=%v)", name, id, owned)
				}
				checked = true
				return outcome.checkErr
			})
		if err == nil || len(owned) != 1 || owned[0] != outcome.id {
			t.Fatalf("%s: err=%v owned=%v", name, err, owned)
		}
		if outcome.createErr != nil && checked {
			t.Fatalf("%s: a failed create was checked", name)
		}
	}
	for name, createErr := range map[string]error{
		"transport uncertainty": errors.New("connection reset"),
		"success without an ID": errors.New("status=200 body={\"data\":"),
		"server error":          errors.New("status=503"),
	} {
		var unknown []error
		_, err := createOwnedSession(func() (string, error) { return "", createErr },
			func(id string) { t.Fatalf("%s: owned %q", name, id) },
			func(err error) { unknown = append(unknown, err) },
			func(string) error { t.Fatalf("%s: checked", name); return nil })
		if err == nil || len(unknown) != 1 {
			t.Fatalf("%s: ambiguous create not reported: err=%v unknown=%v", name, err, unknown)
		}
	}
	rejected := fmt.Errorf("%w: status=400", errCreateRejected)
	if _, err := createOwnedSession(func() (string, error) { return "", rejected },
		func(id string) { t.Fatalf("a rejected create owned %q", id) },
		func(error) { t.Fatal("a definite rejection reported unknown ownership") },
		func(string) error { t.Fatal("a rejected create was checked"); return nil }); !errors.Is(err, errCreateRejected) {
		t.Fatalf("rejected create err = %v", err)
	}
}

// The receipt oracle follows the delivery's current input, not an earlier
// input the delivery was handed back from, and fails closed without one.
func TestCurrentInputReceiptSelectsTheCurrentInput(t *testing.T) {
	database, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, statement := range []string{
		`CREATE TABLE deliveries (delivery_id TEXT PRIMARY KEY, current_input_id TEXT)`,
		`CREATE TABLE delivery_inputs (input_id TEXT PRIMARY KEY, receipt_json TEXT)`,
		`CREATE TABLE delivery_input_deliveries (input_id TEXT, input_index INTEGER, delivery_id TEXT, PRIMARY KEY(input_id,input_index))`,
		`INSERT INTO delivery_inputs VALUES ('inp_old','{"outcome":"deferred","boundary":"no_input_effect"}'),('inp_new','{"outcome":"succeeded","boundary":"steered"}'),('inp_open',NULL),('inp_other','{"outcome":"succeeded"}')`,
		// The earlier, handed-back input is associated first.
		`INSERT INTO delivery_input_deliveries VALUES ('inp_old',1,'del_a'),('inp_new',1,'del_a'),('inp_open',1,'del_b'),('inp_other',1,'del_x')`,
		`INSERT INTO deliveries VALUES ('del_a','inp_new'),('del_b','inp_open'),('del_c',NULL),('del_d','inp_other')`,
	} {
		if _, err := database.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if receipt, err := currentInputReceipt(ctx, database, "del_a"); err != nil || !strings.Contains(string(receipt), "steered") {
		t.Fatalf("current receipt = %s, %v", receipt, err)
	}
	for name, delivery := range map[string]string{
		"current input without a receipt": "del_b",
		"no current input":                "del_c",
		"current input not associated":    "del_d",
		"unknown delivery":                "del_z",
	} {
		if receipt, err := currentInputReceipt(ctx, database, delivery); err == nil {
			t.Fatalf("%s returned %s", name, receipt)
		}
	}
}

func TestOpenCodeModelChecksRejectUnsetAndWrongModels(t *testing.T) {
	if err := checkOpenCodeSessionModel(200, []byte(`{"data":{"id":"ses_a","model":{"id":"big-pickle","providerID":"opencode","variant":"default"}}}`), "ses_a", "opencode", "big-pickle"); err != nil {
		t.Fatal(err)
	}
	for name, response := range map[string]struct {
		status int
		body   string
	}{
		"unset model":   {200, `{"data":{"id":"ses_a"}}`},
		"wrong model":   {200, `{"data":{"id":"ses_a","model":{"id":"exo-free","providerID":"opencode"}}}`},
		"other session": {200, `{"data":{"id":"ses_b","model":{"id":"big-pickle","providerID":"opencode"}}}`},
		"GET failure":   {500, `{"error":"x"}`},
	} {
		if err := checkOpenCodeSessionModel(response.status, []byte(response.body), "ses_a", "opencode", "big-pickle"); err == nil {
			t.Fatalf("session check accepted %s", name)
		}
	}
	if err := checkOpenCodeTurnsModel(200, []byte(`{"data":[{"type":"user"},{"type":"assistant","model":{"id":"big-pickle","providerID":"opencode"}}]}`), "opencode", "big-pickle"); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"unset assistant model": `{"data":[{"type":"assistant"}]}`,
		"wrong assistant model": `{"data":[{"type":"assistant","model":{"id":"big-pickle","providerID":"opencode"}},{"type":"assistant","model":{"id":"exo-free","providerID":"opencode"}}]}`,
		"no assistant turn":     `{"data":[{"type":"user"}]}`,
		"malformed":             `{"data":`,
	} {
		if err := checkOpenCodeTurnsModel(200, []byte(body), "opencode", "big-pickle"); err == nil {
			t.Fatalf("turn check accepted %s", name)
		}
	}
}
