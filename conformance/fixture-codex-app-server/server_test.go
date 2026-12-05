package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInitializeReportsHostPlatform(t *testing.T) {
	ledger := testLedger(t)
	server, output := testServer(t, ledger, defaultScenario())
	initializeServer(t, server)
	result := responseMap(t, responseForID(t, output, "1"))
	want := runtime.GOOS
	if want == "darwin" {
		want = "macos"
	}
	if got := result["platformOs"]; got != want {
		t.Fatalf("platformOs = %v, want %q", got, want)
	}
}

func TestNativeReceiptGateRetainsOneDurableEffectBeforeAcknowledgement(t *testing.T) {
	ledger := testLedger(t)
	scenario := defaultScenario()
	scenario.Methods["turn/start"] = []string{"hold_after_durable"}
	server, output := testServer(t, ledger, scenario)
	initializeServer(t, server)
	threadID := startThread(t, server, output)
	gate := filepath.Join(ledger.dir, "block-turn-receipt")
	if err := os.WriteFile(gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(gate); server.close() })
	params, _ := json.Marshal(map[string]any{"threadId": threadID, "input": []any{map[string]any{"type": "text", "text": "one original input"}}})
	done := make(chan error, 1)
	go func() {
		done <- server.handle(request{ID: json.RawMessage(`100`), Method: "turn/start", Params: params})
	}()
	deadline := time.Now().Add(2 * time.Second)
	reached := false
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(ledger.path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(`"kind":"receipt_gate_waiting"`)) {
			reached = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !reached {
		t.Fatal("native receipt gate not reached")
	}
	select {
	case err := <-done:
		t.Fatalf("receipt returned before gate release: %v", err)
	default:
	}
	data, err := os.ReadFile(ledger.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), `"kind":"turn_accepted"`) != 1 || strings.Count(string(data), `"kind":"turn_durable"`) != 1 {
		t.Fatalf("durable effects=%s", data)
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("receipt not released")
	}
	if responseForID(t, output, "100").Error != nil {
		t.Fatal("released native receipt failed")
	}
}

func TestCompletedTurnPersistsAndExactResumeReadsCorrelation(t *testing.T) {
	ledger := testLedger(t)
	first, output := testServer(t, ledger, defaultScenario())
	initializeServer(t, first)
	threadID := startThread(t, first, output)
	turnStart(t, first, output, threadID, "client-onboarding", "complete")
	first.close()

	second, secondOutput := testServer(t, ledger, defaultScenario())
	initializeServer(t, second)
	handle(t, second, 4, "thread/resume", map[string]any{"threadId": threadID})
	response := responseForID(t, secondOutput, "4")
	if response.Error != nil {
		t.Fatalf("resume failed: %+v", response.Error)
	}
	handle(t, second, 5, "thread/read", map[string]any{"threadId": threadID, "includeTurns": true})
	read := responseMap(t, responseForID(t, secondOutput, "5"))
	encoded, _ := json.Marshal(read)
	if !bytes.Contains(encoded, []byte("client-onboarding")) {
		t.Fatalf("thread/read omitted correlation: %s", encoded)
	}
	if !bytes.Contains(encoded, []byte(`"status":"completed"`)) {
		t.Fatalf("thread/read omitted terminal turn: %s", encoded)
	}
}

func TestZeroTurnThreadIsNotResumable(t *testing.T) {
	ledger := testLedger(t)
	first, output := testServer(t, ledger, defaultScenario())
	initializeServer(t, first)
	threadID := startThread(t, first, output)
	first.close()

	second, secondOutput := testServer(t, ledger, defaultScenario())
	initializeServer(t, second)
	handle(t, second, 3, "thread/resume", map[string]any{"threadId": threadID})
	response := responseForID(t, secondOutput, "3")
	if response.Error == nil || response.Error.Message != "thread not found" {
		t.Fatalf("zero-turn resume = %+v, want thread not found", response.Error)
	}
}

func TestActiveWriterExclusionAndRelease(t *testing.T) {
	ledger := testLedger(t)
	owner, ownerOutput := testServer(t, ledger, defaultScenario())
	initializeServer(t, owner)
	threadID := startThread(t, owner, ownerOutput)
	turnStart(t, owner, ownerOutput, threadID, "durable", "complete")

	contender, contenderOutput := testServer(t, ledger, defaultScenario())
	initializeServer(t, contender)
	handle(t, contender, 9, "thread/resume", map[string]any{"threadId": threadID})
	busy := responseForID(t, contenderOutput, "9")
	if busy.Error == nil || busy.Error.Code != -32600 || !strings.Contains(busy.Error.Message, "active writer") {
		t.Fatalf("competing resume = %+v, want pinned busy error", busy.Error)
	}

	owner.close()
	afterRelease, afterOutput := testServer(t, ledger, defaultScenario())
	initializeServer(t, afterRelease)
	handle(t, afterRelease, 10, "thread/resume", map[string]any{"threadId": threadID})
	if response := responseForID(t, afterOutput, "10"); response.Error != nil {
		t.Fatalf("resume after release failed: %+v", response.Error)
	}
}

func TestCorrelationIsNotIdempotencyKey(t *testing.T) {
	ledger := testLedger(t)
	server, output := testServer(t, ledger, defaultScenario())
	initializeServer(t, server)
	threadID := startThread(t, server, output)
	turnStart(t, server, output, threadID, "same-client-id", "complete")
	turnStart(t, server, output, threadID, "same-client-id", "complete")
	threads, err := ledger.threads()
	if err != nil {
		t.Fatal(err)
	}
	if got := len(threads[threadID].Turns); got != 2 {
		t.Fatalf("durable turns = %d, want 2", got)
	}
}

func TestTurnFaultBoundaries(t *testing.T) {
	tests := []struct {
		name       string
		action     string
		resumable  bool
		correlated bool
	}{
		{name: "accepted only", action: "exit_after_accept"},
		{name: "durable response lost", action: "exit_after_durable", resumable: true, correlated: true},
		{name: "completed response lost", action: "complete_lost_response", resumable: true, correlated: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ledger := testLedger(t)
			scenario := defaultScenario()
			scenario.Methods["turn/start"] = []string{test.action}
			server, output := testServer(t, ledger, scenario)
			initializeServer(t, server)
			threadID := startThread(t, server, output)
			exitCode := 0
			server.exit = func(code int) { exitCode = code }
			err := handleError(server, 8, "turn/start", map[string]any{
				"threadId": threadID, "clientUserMessageId": "fault-correlation",
				"input": []any{map[string]any{"type": "text", "text": "onboard"}},
			})
			if err == nil || exitCode != 86 {
				t.Fatalf("fault exit err/code = %v/%d", err, exitCode)
			}
			server.close()

			threads, err := ledger.threads()
			if err != nil {
				t.Fatal(err)
			}
			if threads[threadID].Durable != test.resumable {
				t.Fatalf("durable = %v, want %v", threads[threadID].Durable, test.resumable)
			}
			durableCorrelation := false
			for _, turn := range threads[threadID].Turns {
				if turn.Durable && turn.CorrelationID == "fault-correlation" {
					durableCorrelation = true
				}
			}
			if durableCorrelation != test.correlated {
				t.Fatalf("durable correlation = %v, want %v", durableCorrelation, test.correlated)
			}
		})
	}
}

func TestReadCanSettleWorkingTurnForReleaseRace(t *testing.T) {
	ledger := testLedger(t)
	scenario := defaultScenario()
	scenario.Methods["turn/start"] = []string{"durable_working"}
	scenario.Methods["thread/read"] = []string{"complete_after_response", "ok"}
	server, output := testServer(t, ledger, scenario)
	initializeServer(t, server)
	threadID := startThread(t, server, output)
	turnStart(t, server, output, threadID, "release-race", "durable_working")

	handle(t, server, 40, "thread/read", map[string]any{"threadId": threadID, "includeTurns": true})
	first, _ := json.Marshal(responseMap(t, responseForID(t, output, "40")))
	if !bytes.Contains(first, []byte(`"type":"active"`)) {
		t.Fatalf("first read did not observe active thread: %s", first)
	}
	if !strings.Contains(output.String(), `"method":"turn/completed"`) {
		t.Fatalf("missing terminal notification: %s", output.String())
	}

	handle(t, server, 41, "thread/read", map[string]any{"threadId": threadID, "includeTurns": true})
	second, _ := json.Marshal(responseMap(t, responseForID(t, output, "41")))
	if !bytes.Contains(second, []byte(`"type":"idle"`)) || !bytes.Contains(second, []byte(`"status":"completed"`)) {
		t.Fatalf("second read did not observe settled turn: %s", second)
	}
}

func TestSteerCompleteReturnsExactReceiptThenSettlesActiveTurn(t *testing.T) {
	ledger := testLedger(t)
	scenario := defaultScenario()
	scenario.Methods["turn/start"] = []string{"durable_working"}
	scenario.Methods["turn/steer"] = []string{"complete"}
	server, output := testServer(t, ledger, scenario)
	initializeServer(t, server)
	threadID := startThread(t, server, output)
	turnStart(t, server, output, threadID, "active-task", "durable_working")
	threads, err := ledger.threads()
	if err != nil {
		t.Fatal(err)
	}
	active := activeTurn(threads[threadID])
	if active == nil {
		t.Fatal("fixture omitted active turn")
	}
	handle(t, server, 42, "turn/steer", map[string]any{
		"threadId": threadID, "expectedTurnId": active.ID, "clientUserMessageId": "delivery-correlation",
		"input": []any{map[string]any{"type": "text", "text": "steer this turn"}},
	})
	response := responseMap(t, responseForID(t, output, "42"))
	if response["turnId"] != active.ID || !strings.Contains(output.String(), `"method":"turn/completed"`) {
		t.Fatalf("steer response=%#v output=%s", response, output.String())
	}
	handle(t, server, 43, "thread/read", map[string]any{"threadId": threadID, "includeTurns": true})
	read, _ := json.Marshal(responseMap(t, responseForID(t, output, "43")))
	if !bytes.Contains(read, []byte(`"type":"idle"`)) || !bytes.Contains(read, []byte(`"status":"completed"`)) {
		t.Fatalf("settled thread=%s", read)
	}
}

func TestSettingsUpdatePersistsWithoutCreatingTurn(t *testing.T) {
	ledger := testLedger(t)
	server, output := testServer(t, ledger, defaultScenario())
	initializeServer(t, server)
	threadID := startThread(t, server, output)
	turnStart(t, server, output, threadID, "settings-persist", "complete")
	handle(t, server, 60, "thread/settings/update", map[string]any{
		"threadId": threadID, "model": "fixture-model", "effort": "medium",
	})
	if response := responseMap(t, responseForID(t, output, "60")); len(response) != 0 {
		t.Fatalf("settings response=%#v", response)
	}
	if !strings.Contains(output.String(), `"method":"thread/settings/updated"`) ||
		!strings.Contains(output.String(), `"effort":"medium"`) {
		t.Fatalf("missing settings notification: %s", output.String())
	}
	handle(t, server, 61, "thread/read", map[string]any{"threadId": threadID, "includeTurns": true})
	read, _ := json.Marshal(responseMap(t, responseForID(t, output, "61")))
	if !bytes.Contains(read, []byte(`"reasoningEffort":"medium"`)) || !bytes.Contains(read, []byte(`"model":"fixture-model"`)) {
		t.Fatalf("settings readback=%s", read)
	}
	server.close()

	threads, err := ledger.threads()
	if err != nil {
		t.Fatal(err)
	}
	if thread := threads[threadID]; thread.Model != "fixture-model" || thread.ReasoningEffort != "medium" || len(thread.Turns) != 1 {
		t.Fatalf("persisted thread=%+v", thread)
	}
	resumed, resumedOutput := testServer(t, ledger, defaultScenario())
	initializeServer(t, resumed)
	handle(t, resumed, 62, "thread/resume", map[string]any{"threadId": threadID})
	projection := responseMap(t, responseForID(t, resumedOutput, "62"))
	encoded, _ := json.Marshal(projection)
	if !bytes.Contains(encoded, []byte(`"reasoningEffort":"medium"`)) || !bytes.Contains(encoded, []byte(`"model":"fixture-model"`)) {
		t.Fatalf("resumed settings=%s", encoded)
	}
}

func TestSettingsUpdateAllowsActiveTurn(t *testing.T) {
	ledger := testLedger(t)
	scenario := defaultScenario()
	scenario.Methods["turn/start"] = []string{"durable_working"}
	server, output := testServer(t, ledger, scenario)
	initializeServer(t, server)
	threadID := startThread(t, server, output)
	turnStart(t, server, output, threadID, "settings-active", "durable_working")
	handle(t, server, 70, "thread/settings/update", map[string]any{
		"threadId": threadID, "model": "fixture-model", "effort": "medium",
	})
	if response := responseForID(t, output, "70"); response.Error != nil {
		t.Fatalf("active settings update failed: %+v", response.Error)
	}
	handle(t, server, 71, "thread/read", map[string]any{"threadId": threadID, "includeTurns": true})
	read, _ := json.Marshal(responseMap(t, responseForID(t, output, "71")))
	if !bytes.Contains(read, []byte(`"type":"active"`)) || !bytes.Contains(read, []byte(`"reasoningEffort":"medium"`)) {
		t.Fatalf("active readback=%s", read)
	}
}

func TestModelListSupportsPaginationAndBoundedFaults(t *testing.T) {
	ledger := testLedger(t)
	scenario := defaultScenario()
	scenario.Methods["model/list"] = []string{"paged", "paged"}
	server, output := testServer(t, ledger, scenario)
	initializeServer(t, server)
	handle(t, server, 80, "model/list", map[string]any{"includeHidden": true, "limit": 128})
	first := responseMap(t, responseForID(t, output, "80"))
	if first["nextCursor"] != "fixture-page-2" {
		t.Fatalf("first page=%#v", first)
	}
	handle(t, server, 81, "model/list", map[string]any{"includeHidden": true, "limit": 128, "cursor": "fixture-page-2"})
	second := responseMap(t, responseForID(t, output, "81"))
	if second["nextCursor"] != nil {
		t.Fatalf("second page=%#v", second)
	}
}

func TestThreadListFiltersWorkspaceAndPublishesCompleteRootEntries(t *testing.T) {
	ledger := testLedger(t)
	workspace := filepath.Join(ledger.dir, "workspace")
	otherWorkspace := filepath.Join(ledger.dir, "other")
	older := seedDurableThread(t, ledger, workspace, "fixture-model", "low")
	newer := seedDurableThread(t, ledger, workspace, "fixture-model", "medium")
	seedDurableThread(t, ledger, otherWorkspace, "fixture-model", "high")
	if _, err := ledger.append(ledgerEvent{Kind: "thread_started", CWD: workspace, Model: "fixture-model", ReasoningEffort: "low"}); err != nil {
		t.Fatal(err)
	}

	server, output := testServer(t, ledger, defaultScenario())
	initializeServer(t, server)
	handle(t, server, 82, "thread/list", validThreadListParams(workspace, nil))
	result := responseMap(t, responseForID(t, output, "82"))
	data, ok := result["data"].([]any)
	if !ok || len(data) != 2 || result["nextCursor"] != nil {
		t.Fatalf("thread/list result=%#v", result)
	}
	first, firstOK := data[0].(map[string]any)
	second, secondOK := data[1].(map[string]any)
	if !firstOK || !secondOK || first["id"] != newer || second["id"] != older {
		t.Fatalf("thread/list order=%#v", data)
	}
	for _, key := range []string{"cliVersion", "createdAt", "cwd", "ephemeral", "id", "model", "modelProvider", "parentThreadId", "preview", "projectId", "reasoningEffort", "sessionId", "source", "status", "turns", "updatedAt"} {
		if _, present := first[key]; !present {
			t.Fatalf("thread/list item omitted %s: %#v", key, first)
		}
	}
	if first["cwd"] != workspace || first["model"] != "fixture-model" || first["reasoningEffort"] != "medium" || first["source"] != "vscode" {
		t.Fatalf("thread/list item=%#v", first)
	}
}

func TestThreadListPaginatesDurableCatalogAndRejectsBadFilters(t *testing.T) {
	ledger := testLedger(t)
	workspace := filepath.Join(ledger.dir, "workspace")
	for index := 0; index < 129; index++ {
		seedDurableThread(t, ledger, workspace, "fixture-model", "low")
	}
	server, output := testServer(t, ledger, defaultScenario())
	initializeServer(t, server)
	handle(t, server, 83, "thread/list", validThreadListParams(workspace, nil))
	first := responseMap(t, responseForID(t, output, "83"))
	firstData, _ := first["data"].([]any)
	cursor, _ := first["nextCursor"].(string)
	if len(firstData) != 128 || cursor != "fixture-thread-offset:128" {
		t.Fatalf("first thread page count/cursor=%d/%q", len(firstData), cursor)
	}
	handle(t, server, 84, "thread/list", validThreadListParams(workspace, &cursor))
	second := responseMap(t, responseForID(t, output, "84"))
	secondData, _ := second["data"].([]any)
	if len(secondData) != 1 || second["nextCursor"] != nil {
		t.Fatalf("second thread page=%#v", second)
	}

	invalid := validThreadListParams(workspace, nil)
	invalid["archived"] = true
	handle(t, server, 85, "thread/list", invalid)
	if response := responseForID(t, output, "85"); response.Error == nil || response.Error.Code != -32602 {
		t.Fatalf("invalid thread filters accepted: %+v", response)
	}

	// The adoption list's parameters: newest update first, no state-DB flag.
	updated := validThreadListParams(workspace, nil)
	updated["sortKey"] = "updated_at"
	updated["limit"] = 50
	delete(updated, "useStateDbOnly")
	handle(t, server, 86, "thread/list", updated)
	updatedPage := responseMap(t, responseForID(t, output, "86"))
	updatedData, _ := updatedPage["data"].([]any)
	if len(updatedData) != 50 || updatedPage["nextCursor"] != "fixture-thread-offset:50" {
		t.Fatalf("updated_at thread page count/cursor=%d/%v", len(updatedData), updatedPage["nextCursor"])
	}
	unknown := validThreadListParams(workspace, nil)
	unknown["sortKey"] = "title"
	handle(t, server, 87, "thread/list", unknown)
	if response := responseForID(t, output, "87"); response.Error == nil || response.Error.Code != -32602 {
		t.Fatalf("unknown sort key accepted: %+v", response)
	}
}

func TestProtocolRunProducesPinnedAppServerResponsesAndNotifications(t *testing.T) {
	ledger := testLedger(t)
	input := strings.Join([]string{
		`{"id":1,"method":"initialize","params":{"clientInfo":{"name":"test","version":"1"}}}`,
		`{"method":"initialized","params":{}}`,
		`{"id":2,"method":"thread/start","params":{"cwd":"` + ledger.dir + `","sessionStartSource":"startup"}}`,
	}, "\n") + "\n"
	var output bytes.Buffer
	server := newServer(ledger, defaultScenario(), strings.NewReader(input), &output)
	if err := server.run(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), `"method":"thread/started"`) {
		t.Fatalf("missing thread notification: %s", output.String())
	}
	if response := responseForID(t, &output, "2"); response.Error != nil {
		t.Fatalf("thread/start failed: %+v", response.Error)
	}
	if strings.Contains(output.String(), `"id":null`) {
		t.Fatalf("initialized notification produced a response: %s", output.String())
	}
}

func TestSandboxWireShapesMatchPinnedProtocol(t *testing.T) {
	ledger := testLedger(t)
	server, output := testServer(t, ledger, defaultScenario())
	initializeServer(t, server)
	handle(t, server, 2, "thread/start", map[string]any{
		"cwd": ledger.dir, "sandbox": map[string]any{"type": "dangerFullAccess"},
	})
	if response := responseForID(t, output, "2"); response.Error == nil || response.Error.Code != -32602 {
		t.Fatalf("thread/start accepted SandboxPolicy object: %+v", response)
	}

	server, output = testServer(t, ledger, defaultScenario())
	initializeServer(t, server)
	threadID := startThread(t, server, output)
	handle(t, server, 3, "turn/start", map[string]any{
		"threadId":      threadID,
		"input":         []any{map[string]any{"type": "text", "text": "onboard"}},
		"sandboxPolicy": "danger-full-access",
	})
	if response := responseForID(t, output, "3"); response.Error == nil || response.Error.Code != -32602 {
		t.Fatalf("turn/start accepted SandboxMode string: %+v", response)
	}
}

func TestLedgerConcurrentSequences(t *testing.T) {
	ledger := testLedger(t)
	const count = 24
	var group sync.WaitGroup
	errorsChannel := make(chan error, count)
	for index := 0; index < count; index++ {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := ledger.append(ledgerEvent{Kind: "test"})
			errorsChannel <- err
		}()
	}
	group.Wait()
	close(errorsChannel)
	for err := range errorsChannel {
		if err != nil {
			t.Fatal(err)
		}
	}
	events, err := ledger.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != count {
		t.Fatalf("events = %d, want %d", len(events), count)
	}
	for index, event := range events {
		if event.Sequence != int64(index+1) {
			t.Fatalf("sequence[%d] = %d", index, event.Sequence)
		}
	}
}

func TestScenarioRejectsUnsafeAndUnknownConfiguration(t *testing.T) {
	dir := t.TempDir()
	unsafe := filepath.Join(dir, "unsafe.json")
	if err := os.WriteFile(unsafe, []byte(`{"version":1}`), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unsafe, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := loadScenario(unsafe); err == nil {
		t.Fatal("group-writable scenario accepted")
	}
	valid := filepath.Join(dir, "scenario.json")
	if err := os.WriteFile(valid, []byte(`{"version":1,"methods":{"turn/start":["unknown"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadScenario(valid); err == nil {
		t.Fatal("unknown action accepted")
	}
}

func testLedger(t *testing.T) *ledger {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ledger, err := openLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ledger
}

func testServer(t *testing.T, ledger *ledger, scenario scenario) (*server, *bytes.Buffer) {
	t.Helper()
	output := new(bytes.Buffer)
	return newServer(ledger, scenario, strings.NewReader(""), output), output
}

func initializeServer(t *testing.T, server *server) {
	t.Helper()
	handle(t, server, 1, "initialize", map[string]any{"clientInfo": map[string]any{"name": "test", "version": "1"}})
}

func startThread(t *testing.T, server *server, output *bytes.Buffer) string {
	t.Helper()
	handle(t, server, 2, "thread/start", map[string]any{"cwd": server.ledger.dir, "sessionStartSource": "startup"})
	result := responseMap(t, responseForID(t, output, "2"))
	thread, ok := result["thread"].(map[string]any)
	if !ok {
		t.Fatalf("thread/start result = %#v", result)
	}
	threadID, _ := thread["id"].(string)
	if !canonicalID.MatchString(threadID) {
		t.Fatalf("invalid thread ID %q", threadID)
	}
	return threadID
}

func turnStart(t *testing.T, server *server, output *bytes.Buffer, threadID, correlation, action string) {
	t.Helper()
	requestID := len(strings.Split(strings.TrimSpace(output.String()), "\n")) + 10
	handle(t, server, requestID, "turn/start", map[string]any{
		"threadId": threadID, "clientUserMessageId": correlation,
		"input": []any{map[string]any{"type": "text", "text": "onboard"}},
	})
	if response := responseForID(t, output, fmt.Sprint(requestID)); response.Error != nil {
		t.Fatalf("turn/start (%s) failed: %+v", action, response.Error)
	}
}

func seedDurableThread(t *testing.T, ledger *ledger, cwd, model, effort string) string {
	t.Helper()
	started, err := ledger.append(ledgerEvent{Kind: "thread_started", CWD: cwd, Model: model, ReasoningEffort: effort})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := ledger.append(ledgerEvent{Kind: "turn_accepted", ThreadID: started.ThreadID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ledger.append(ledgerEvent{Kind: "turn_durable", ThreadID: started.ThreadID, TurnID: accepted.TurnID}); err != nil {
		t.Fatal(err)
	}
	if _, err = ledger.append(ledgerEvent{Kind: "turn_completed", ThreadID: started.ThreadID, TurnID: accepted.TurnID}); err != nil {
		t.Fatal(err)
	}
	return started.ThreadID
}

func validThreadListParams(cwd string, cursor *string) map[string]any {
	params := map[string]any{
		"archived": false, "cwd": cwd, "limit": 128, "sortDirection": "desc", "sortKey": "created_at",
		"sourceKinds": []string{"cli", "vscode", "exec", "appServer"}, "useStateDbOnly": false,
	}
	if cursor != nil {
		params["cursor"] = *cursor
	}
	return params
}

func handle(t *testing.T, server *server, id int, method string, params any) {
	t.Helper()
	if err := handleError(server, id, method, params); err != nil {
		t.Fatal(err)
	}
}

func handleError(server *server, id int, method string, params any) error {
	encoded, _ := json.Marshal(params)
	return server.handle(request{ID: json.RawMessage(fmt.Sprint(id)), Method: method, Params: encoded})
}

func responseForID(t *testing.T, output *bytes.Buffer, id string) response {
	t.Helper()
	scanner := bufio.NewScanner(bytes.NewReader(output.Bytes()))
	for scanner.Scan() {
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(scanner.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if string(envelope["id"]) != id {
			continue
		}
		var result response
		if err := json.Unmarshal(scanner.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	t.Fatalf("response %s not found in %s", id, output.String())
	return response{}
}

func responseMap(t *testing.T, response response) map[string]any {
	t.Helper()
	if response.Error != nil {
		t.Fatalf("unexpected error: %+v", response.Error)
	}
	result, ok := response.Result.(map[string]any)
	if ok {
		return result
	}
	encoded, err := json.Marshal(response.Result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestDecodeRequestRejectsOversize(t *testing.T) {
	_, err := decodeRequest(bytes.Repeat([]byte("x"), maxProtocolLine+1))
	if err == nil {
		t.Fatal("oversized request accepted")
	}
}
