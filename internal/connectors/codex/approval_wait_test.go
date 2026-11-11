package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// waitFixture drives one rollout observer with hook calls and rollout lines
// on one clock and records every display the connector would publish.
type waitFixture struct {
	*rolloutFixture
	published []nativeActivity
	routing   []string
}

func newWaitFixture(t *testing.T) *waitFixture {
	t.Helper()
	fixture := &waitFixture{rolloutFixture: newRolloutFixture(t)}
	fixture.step() // startup scan of the empty rollout: nothing is open yet
	fixture.published = nil
	return fixture
}

func (fixture *waitFixture) clock() time.Time {
	fixture.ordinal++
	return fixture.now.Add(time.Duration(fixture.ordinal) * time.Millisecond)
}

func (fixture *waitFixture) step() {
	fixture.now = fixture.now.Add(rolloutPollInterval)
	routing, display, publish := fixture.observer.publishable(fixture.now)
	fixture.routing = append(fixture.routing, fmt.Sprintf("%s@%v", routing.Status, routing.ObservedAt))
	if publish {
		fixture.published = append(fixture.published, display)
	}
}

func (fixture *waitFixture) hook(turn, event string) time.Time {
	at := fixture.clock()
	fixture.observer.hookEvent(turn, event, at)
	fixture.step()
	return at
}

func (fixture *waitFixture) rollout(kind, turn string) time.Time {
	at := fixture.record(kind, turn, "")
	fixture.step()
	return at
}

func (fixture *waitFixture) statuses() []string {
	var out []string
	for _, activity := range fixture.published {
		if len(out) == 0 || out[len(out)-1] != activity.Status {
			out = append(out, activity.Status)
		}
	}
	return out
}

func expectStatuses(t *testing.T, fixture *waitFixture, want ...string) {
	t.Helper()
	if got := fixture.statuses(); !reflect.DeepEqual(got, want) {
		t.Fatalf("published %v, want %v", got, want)
	}
}

func TestApprovalWaitApprovedTurn(t *testing.T) { // U-1 (a)
	fixture := newWaitFixture(t)
	t0 := fixture.rollout("task_started", "t1")
	t1 := fixture.hook("t1", "permission_request")
	t2 := fixture.hook("t1", "post_tool_use")
	t3 := fixture.rollout("task_complete", "t1")
	expectStatuses(t, fixture, "busy", "waiting", "busy", "idle")
	for index, want := range []time.Time{t0, t1, t2, t3} {
		if at := fixture.published[index].ObservedAt; at == nil || !at.Equal(want) {
			t.Fatalf("publication %d observed at %v, want %v", index, at, want)
		}
	}
	waiting := fixture.published[1]
	if waiting.Reason == nil || waiting.Reason.Code != "waiting_for_user" || waiting.Reason.Summary != "Waiting in its own app." {
		t.Fatalf("reason = %+v", waiting.Reason)
	}
}

func TestApprovalWaitRefusedTurn(t *testing.T) { // U-1 (b)
	fixture := newWaitFixture(t)
	fixture.rollout("task_started", "t1")
	fixture.hook("t1", "permission_request")
	t2 := fixture.rollout("turn_aborted", "t1")
	expectStatuses(t, fixture, "busy", "waiting", "idle")
	if at := fixture.published[2].ObservedAt; at == nil || !at.Equal(t2) {
		t.Fatalf("idle observed at %v, want %v", at, t2)
	}
}

func TestApprovalWaitStaysForRecordsAtOrBeforeIt(t *testing.T) { // U-1 (c)
	fixture := newWaitFixture(t)
	at := fixture.hook("t1", "permission_request")
	for _, stamp := range []time.Time{at, at.Add(-time.Millisecond)} {
		fixture.append(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"task_started","turn_id":"other"}}`+"\n", stamp.Format(time.RFC3339Nano)))
		fixture.step()
	}
	expectStatuses(t, fixture, "waiting")
	if len(fixture.published) != 1 || fixture.observer.display.Status != "waiting" {
		t.Fatalf("published %d, display %+v", len(fixture.published), fixture.observer.display)
	}
	// The wait is still pending: its own hook ends it.
	fixture.hook("t1", "post_tool_use")
	expectStatuses(t, fixture, "waiting", "busy")
}

func TestApprovalWaitEndsByALaterRolloutRecord(t *testing.T) { // CW-3
	fixture := newWaitFixture(t)
	fixture.rollout("task_started", "t1")
	at := fixture.hook("t1", "permission_request")
	fixture.append(fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}`+"\n", at.Add(time.Millisecond).Format(time.RFC3339Nano)))
	fixture.step()
	expectStatuses(t, fixture, "busy", "waiting", "idle")
	before := len(fixture.published)
	fixture.hook("t1", "post_tool_use") // late: the rollout already ended the wait
	if len(fixture.published) != before {
		t.Fatalf("late hook published %+v", fixture.published[before:])
	}
}

func TestApprovalWaitLateHookNeverRevivesAnEndedTurn(t *testing.T) { // U-1 (d)
	fixture := newWaitFixture(t)
	fixture.rollout("task_started", "t1")
	fixture.rollout("turn_aborted", "t1")
	before := len(fixture.published)
	display := fixture.observer.display
	for _, event := range []string{"post_tool_use", "stop"} {
		fixture.hook("t1", event)
	}
	if len(fixture.published) != before || !sameActivity(display, fixture.observer.display) {
		t.Fatalf("late hook published %+v, display %+v", fixture.published[before:], fixture.observer.display)
	}
	expectStatuses(t, fixture, "busy", "idle")
}

func TestApprovalWaitTwoRequestsOneEnd(t *testing.T) { // U-1 (e)
	fixture := newWaitFixture(t)
	fixture.rollout("task_started", "t1")
	first := fixture.hook("t1", "permission_request")
	second := fixture.hook("t1", "permission_request")
	fixture.hook("t1", "post_tool_use")
	expectStatuses(t, fixture, "busy", "waiting", "busy")
	if !second.After(first) || !fixture.published[2].ObservedAt.Equal(second) {
		t.Fatalf("second request must re-date the wait: %+v", fixture.published)
	}
	// One end for one pending wait: the next hook for the turn is late.
	before := len(fixture.published)
	fixture.hook("t1", "stop")
	if len(fixture.published) != before {
		t.Fatalf("second end published: %+v", fixture.published[before:])
	}
}

func TestApprovalWaitOtherTurnHookDoesNotEndIt(t *testing.T) {
	fixture := newWaitFixture(t)
	fixture.hook("t1", "permission_request")
	fixture.hook("t2", "post_tool_use")
	fixture.hook("t2", "stop")
	expectStatuses(t, fixture, "waiting")
	fixture.hook("t1", "stop")
	expectStatuses(t, fixture, "waiting", "busy")
}

// U-1 and U-2 over every order: after each step a pending wait reads waiting,
// a hook without a pending wait changes nothing, and routing never differs
// from a rollout-only observer fed the same rollout lines.
func TestApprovalWaitEveryOrder(t *testing.T) {
	kinds := []string{"task_started", "task_complete", "turn_aborted", "permission_request", "post_tool_use", "stop"}
	var sequences [][]string
	var build func(prefix []string)
	build = func(prefix []string) {
		if len(prefix) > 0 {
			sequences = append(sequences, append([]string(nil), prefix...))
		}
		if len(prefix) == 4 {
			return
		}
		for _, kind := range kinds {
			build(append(prefix, kind))
		}
	}
	build(nil)
	for _, sequence := range sequences {
		with, without := newWaitFixture(t), newWaitFixture(t)
		var pending string // the model: turn of the pending wait, or ""
		var waitAt time.Time
		for _, kind := range sequence {
			before := with.observer.display
			switch kind {
			case "task_started", "task_complete", "turn_aborted":
				at := with.record(kind, "t1", "")
				without.ordinal = with.ordinal - 1
				without.record(kind, "t1", "")
				if pending != "" && at.After(waitAt) {
					pending = ""
				}
				with.step()
				without.step()
			case "permission_request":
				waitAt = with.hook("t1", kind)
				pending = "t1"
				without.ordinal = with.ordinal
				without.step()
			default:
				had := pending != ""
				at := with.hook("t1", kind)
				without.ordinal = with.ordinal
				without.step()
				pending = ""
				if !had && !sameActivity(before, with.observer.display) {
					t.Fatalf("%v: late %s at %v changed display %+v -> %+v", sequence, kind, at, before, with.observer.display)
				}
			}
			if pending != "" && with.observer.display.Status != "waiting" {
				t.Fatalf("%v: wait pending but display %+v", sequence, with.observer.display)
			}
			if got, want := with.routing[len(with.routing)-1], without.routing[len(without.routing)-1]; got != want {
				t.Fatalf("%v: routing %s, rollout-only %s", sequence, got, want)
			}
		}
	}
}

// A wait pending in a replaced or unjoined thread is never shown elsewhere:
// the tool records only for the active, joined thread's room.
type waitTestRoom struct {
	*routerTestRoom
	mu    sync.Mutex
	calls [][3]string
}

func (room *waitTestRoom) sessionEvent(turnID, event string, _ time.Time) {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.calls = append(room.calls, [3]string{room.attachment.NativeSubject, turnID, event})
}

func newWaitRouter(t *testing.T, rooms map[string]*waitTestRoom) *mcp.ClientSession {
	t.Helper()
	router := newBYOCRouter(context.Background(), nil, func(_ context.Context, _ context.Context, subject string) (pushRoom, error) {
		return rooms[subject], nil
	}, func(_ context.Context, subject, _ string) (localroom.JoinResult, error) {
		return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: rooms[subject].attachment.MemberID, EnrollmentRevision: 1, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
	})
	routerTestCleanup(t, router)
	return connectRouterMCP(t, router)
}

func callSessionEvent(t *testing.T, client *mcp.ClientSession, meta string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "session_event", Meta: mcp.Meta{threadIDMetaKey: meta}, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func expectEmptyAnswer(t *testing.T, result *mcp.CallToolResult) {
	t.Helper()
	if result.IsError {
		t.Fatalf("error answer: %+v", result)
	}
	if value, ok := result.StructuredContent.(map[string]any); !ok || len(value) != 0 {
		t.Fatalf("structured answer = %#v, want {}", result.StructuredContent)
	}
	if len(result.Content) != 1 || strings.TrimSpace(result.Content[0].(*mcp.TextContent).Text) != "{}" {
		raw, _ := json.Marshal(result.Content)
		t.Fatalf("content = %s, want exactly {}", raw)
	}
}

func resultText(result *mcp.CallToolResult) string {
	if len(result.Content) == 0 {
		return ""
	}
	return result.Content[0].(*mcp.TextContent).Text
}

func TestSessionEventTool(t *testing.T) { // U-3
	rooms := map[string]*waitTestRoom{testThreadID: {routerTestRoom: newRouterTestRoom(testThreadID)}, secondRouterThread: {routerTestRoom: newRouterTestRoom(secondRouterThread)}}
	client := newWaitRouter(t, rooms)
	args := func(subject, turn, event string) map[string]any {
		return map[string]any{"native_subject": subject, "turn_id": turn, "event": event}
	}
	// A thread that has not joined answers {} and records nothing, twice.
	for range 2 {
		expectEmptyAnswer(t, callSessionEvent(t, client, testThreadID, args(testThreadID, "t1", "permission_request")))
	}
	for _, thread := range []string{testThreadID, secondRouterThread} {
		if result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "join", Meta: mcp.Meta{threadIDMetaKey: thread}, Arguments: map[string]any{"idempotency_key": "join-" + thread}}); err != nil || result.IsError {
			t.Fatalf("join: %v %+v", err, result)
		}
	}
	// The second thread's join made it the active one: the first records nothing.
	for range 2 {
		expectEmptyAnswer(t, callSessionEvent(t, client, testThreadID, args(testThreadID, "t1", "permission_request")))
	}
	expectEmptyAnswer(t, callSessionEvent(t, client, secondRouterThread, args(secondRouterThread, "t9", "stop")))
	for _, event := range []string{"permission_request", "post_tool_use", "stop"} {
		expectEmptyAnswer(t, callSessionEvent(t, client, secondRouterThread, args(secondRouterThread, strings.Repeat("x", 128), event)))
	}
	if len(rooms[testThreadID].calls) != 0 || len(rooms[secondRouterThread].calls) != 4 {
		t.Fatalf("recorded first %v second %v", rooms[testThreadID].calls, rooms[secondRouterThread].calls)
	}
	for _, test := range []struct {
		name string
		meta string
		args map[string]any
		want string
	}{
		{"wrong subject", secondRouterThread, args(testThreadID, "t1", "stop"), "native_subject does not match Codex-owned thread metadata"},
		{"empty turn", secondRouterThread, args(secondRouterThread, "", "stop"), "invalid turn_id"},
		{"long turn", secondRouterThread, args(secondRouterThread, strings.Repeat("x", 129), "stop"), "invalid turn_id"},
		{"unknown event", secondRouterThread, args(secondRouterThread, "t1", "session_start"), "unsupported Codex session event"},
	} {
		result := callSessionEvent(t, client, test.meta, test.args)
		if !result.IsError || !strings.Contains(resultText(result), test.want) {
			t.Errorf("%s: %+v, want error %q", test.name, result, test.want)
		}
	}
	if len(rooms[secondRouterThread].calls) != 4 {
		t.Fatalf("a refused call recorded: %v", rooms[secondRouterThread].calls)
	}
}

func TestSessionEventManagedConnectorAnswersEmpty(t *testing.T) { // U-3
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return &fakeRoom{}, nil })
	connector.managed = true
	client := connectTestMCP(t, connector)
	for range 2 {
		result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "session_event", Meta: mcp.Meta{threadIDMetaKey: testThreadID},
			Arguments: map[string]any{"native_subject": testThreadID, "turn_id": "t1", "event": "permission_request"}})
		if err != nil {
			t.Fatal(err)
		}
		expectEmptyAnswer(t, result)
	}
}

func TestSessionEventDescription(t *testing.T) {
	connector := newConnector(context.Background(), func(context.Context, string) (Room, error) { return &fakeRoom{}, nil })
	client := connectTestMCP(t, connector)
	listed, err := client.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == "session_event" {
			if tool.Description != "Hook entry: records a Codex approval wait and its end for Teamup activity. Not for model use." {
				t.Fatalf("description %q", tool.Description)
			}
			return
		}
	}
	t.Fatal("session_event is not offered")
}

// U-4: setup files.
func hooksFile(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".codex", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func planFor(t *testing.T, root string, install bool) (BootstrapPlan, error) {
	t.Helper()
	if install {
		return PlanBootstrap(root, "teamup", "/usr/bin/codex", "prj_00000000000000000000000000")
	}
	return PlanUnbootstrap(root)
}

func applyPlan(t *testing.T, root string, install bool) {
	t.Helper()
	plan, err := planFor(t, root, install)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(plan); err != nil {
		t.Fatal(err)
	}
}

const wantHooksJSON = `{
  "hooks": {
    "PermissionRequest": [
      {
        "hooks": [
          {
            "input": {
              "event": "permission_request",
              "native_subject": "${session_id}",
              "turn_id": "${turn_id}"
            },
            "server": "teamup",
            "timeout": 10,
            "tool": "session_event",
            "type": "mcp_tool"
          }
        ]
      }
    ],
    "PostToolUse": [
      {
        "hooks": [
          {
            "input": {
              "event": "post_tool_use",
              "native_subject": "${session_id}",
              "turn_id": "${turn_id}"
            },
            "server": "teamup",
            "timeout": 10,
            "tool": "session_event",
            "type": "mcp_tool"
          }
        ]
      }
    ],
    "SessionStart": [
      {
        "hooks": [
          {
            "input": {
              "native_subject": "${session_id}",
              "source": "${source}"
            },
            "server": "teamup",
            "statusMessage": "Connecting this Codex thread to Teamup",
            "timeout": 30,
            "tool": "attach",
            "type": "mcp_tool"
          }
        ],
        "matcher": "^(startup|resume|clear|compact)$"
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "input": {
              "event": "stop",
              "native_subject": "${session_id}",
              "turn_id": "${turn_id}"
            },
            "server": "teamup",
            "timeout": 10,
            "tool": "session_event",
            "type": "mcp_tool"
          }
        ]
      }
    ]
  }
}
`

func TestCodexInstallWritesFourOwnedGroups(t *testing.T) { // U-4
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(root); state != InstallNotInstalled {
		t.Fatalf("empty project: %s", state)
	}
	applyPlan(t, root, true)
	if got := hooksFile(t, root); got != wantHooksJSON {
		t.Fatalf("hooks.json:\n%s", got)
	}
	if state := InspectBootstrap(root); state != InstallInstalled {
		t.Fatalf("after install: %s", state)
	}
	plan, err := planFor(t, root, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range plan.Changes {
		if string(change.Before) != string(change.After) {
			t.Fatalf("a second install changes %s", change.Path)
		}
	}
	applyPlan(t, root, false)
	if state := InspectBootstrap(root); state != InstallNotInstalled {
		t.Fatalf("after uninstall: %s", state)
	}
	if got := hooksFile(t, root); strings.Contains(got, "teamup") {
		t.Fatalf("uninstall left Teamup hooks:\n%s", got)
	}
}

func TestCodexInstallFromOldAttachOnlyProjectReadsInvalidUntilReinstalled(t *testing.T) { // U-4
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	applyPlan(t, root, true)
	path := filepath.Join(root, ".codex", "hooks.json")
	var document map[string]map[string]any
	if err := json.Unmarshal([]byte(hooksFile(t, root)), &document); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"PermissionRequest", "PostToolUse", "Stop"} {
		delete(document["hooks"], event)
	}
	old, _ := json.MarshalIndent(document, "", "  ")
	if err := os.WriteFile(path, append(old, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if state := InspectBootstrap(root); state != InstallInvalid {
		t.Fatalf("attach-only project: %s", state)
	}
	applyPlan(t, root, true)
	if got := hooksFile(t, root); got != wantHooksJSON {
		t.Fatalf("after reinstall:\n%s", got)
	}
	if state := InspectBootstrap(root); state != InstallInstalled {
		t.Fatalf("after reinstall: %s", state)
	}
}

func TestCodexInstallKeepsTheUsersOwnGroupsAndRefusesMixedOnes(t *testing.T) { // U-4
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	own := `{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo mine"}]}]}}`
	if err := os.WriteFile(path, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	applyPlan(t, root, true)
	var document struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(hooksFile(t, root)), &document); err != nil {
		t.Fatal(err)
	}
	groups := document.Hooks["PermissionRequest"]
	if len(groups) != 2 || groups[0]["matcher"] != "Bash" || !strings.Contains(fmt.Sprint(groups[1]), "session_event") {
		t.Fatalf("PermissionRequest groups = %v", groups)
	}
	applyPlan(t, root, false)
	if got := hooksFile(t, root); !strings.Contains(got, "echo mine") || strings.Contains(got, "teamup") {
		t.Fatalf("uninstall must leave only the user's group:\n%s", got)
	}

	mixed := `{"hooks":{"Stop":[{"hooks":[{"type":"mcp_tool","server":"teamup","tool":"session_event","input":{}},{"type":"command","command":"echo mine"}]}]}}`
	if err := os.WriteFile(path, []byte(mixed), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := planFor(t, root, true); err == nil || err.Error() != "conflicting Teamup Codex Stop hook already exists in "+path {
		t.Fatalf("mixed Stop group: %v", err)
	}
	if got := hooksFile(t, root); got != mixed {
		t.Fatalf("a refused install edited the file:\n%s", got)
	}
}

func TestCodexInstallRefreshesAnOlderOwnedGroupInPlace(t *testing.T) { // U-4
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	older := `{"hooks":{"Stop":[{"matcher":"x","hooks":[{"type":"mcp_tool","server":"teamup","tool":"session_event","input":{"event":"stop"},"timeout":3}]}]}}`
	if err := os.WriteFile(path, []byte(older), 0o644); err != nil {
		t.Fatal(err)
	}
	applyPlan(t, root, true)
	if got := hooksFile(t, root); got != wantHooksJSON {
		t.Fatalf("older owned Stop group not refreshed in place:\n%s", got)
	}
}

// CW-10: recording is in memory; the room is told later by the observer loop.
func TestRoomSessionEventNeverWaitsOnThePublication(t *testing.T) {
	room := &localRoom{rollout: newRolloutObserver(testThreadID), wake: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 3 {
			room.sessionEvent("t1", "permission_request", time.Now().UTC())
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("session event waited")
	}
	select {
	case <-room.wake:
	default:
		t.Fatal("the observer loop was not woken")
	}
	_, display, publish := room.rollout.publishable(time.Now())
	if !publish || display.Status != "waiting" {
		t.Fatalf("publish=%v display=%+v", publish, display)
	}
}

// The watcher retires a fenced attachment asynchronously. A hook received
// after the dismissal records nothing even before the watcher takes the lock.
func TestSessionEventDismissedBeforeWatcherRetires(t *testing.T) {
	room := &waitTestRoom{routerTestRoom: newRouterTestRoom(testThreadID)}
	room.terminal = localroom.ErrMemberDismissed
	close(room.fenced)
	router := &byocRouter{active: &threadAttachment{slot: &threadSlot{subject: testThreadID}, room: room}}
	_, value, err := router.sessionEvent(context.Background(), routerRequest(testThreadID), sessionEventInput{
		NativeSubject: testThreadID, TurnID: "turn", Event: "permission_request",
	})
	if err != nil || value != (sessionEventOutput{}) {
		t.Fatalf("answer = %+v, %v; want {} without error", value, err)
	}
	if len(room.calls) != 0 {
		t.Fatalf("a dismissed thread recorded a hook: %+v", room.calls)
	}
}

// codexwait.yaml: the advertised schema carries the bounds, on both surfaces.
func TestSessionEventAdvertisedSchema(t *testing.T) {
	check := func(t *testing.T, client *mcp.ClientSession) {
		listed, err := client.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range listed.Tools {
			if tool.Name != "session_event" {
				continue
			}
			raw, _ := json.Marshal(tool.InputSchema)
			var schema map[string]any
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			properties := schema["properties"].(map[string]any)
			turn := properties["turn_id"].(map[string]any)
			if turn["minLength"] != float64(1) || turn["maxLength"] != float64(128) {
				t.Errorf("turn_id = %+v", turn)
			}
			if event := properties["event"].(map[string]any); !reflect.DeepEqual(event["enum"], []any{"permission_request", "post_tool_use", "stop"}) {
				t.Errorf("event = %+v", event)
			}
			return
		}
		t.Fatal("session_event is not offered")
	}
	t.Run("managed", func(t *testing.T) {
		check(t, connectTestMCP(t, newConnector(context.Background(), func(context.Context, string) (Room, error) { return &fakeRoom{}, nil })))
	})
	t.Run("own app", func(t *testing.T) {
		router := newBYOCRouter(context.Background(), nil, nil, nil)
		routerTestCleanup(t, router)
		check(t, connectRouterMCP(t, router))
	})
}
