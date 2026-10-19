package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/acp"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/conversation"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history/codexhistory"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history/opencodehist"
	managedopencode "github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// The live controllers satisfy the narrow sources the readers use.
var (
	_ codexhistory.Source = (*codex.Controller)(nil)
	_ opencodehist.Source = (*managedopencode.Controller)(nil)
)

type fakeConversations struct {
	turns    conversation.TurnsPage
	page     conversation.ConversationPage
	item     history.Item
	itemErr  error
	err      error
	lastArgs []any
}

func (f *fakeConversations) Turns(_ context.Context, id string, limit int, cursor string) (conversation.TurnsPage, error) {
	f.lastArgs = []any{id, limit, cursor}
	return f.turns, f.err
}
func (f *fakeConversations) Conversation(_ context.Context, id string, limit int, cursor string) (conversation.ConversationPage, error) {
	f.lastArgs = []any{id, limit, cursor}
	return f.page, f.err
}
func (f *fakeConversations) Item(_ context.Context, id, turn, item string) (history.Item, error) {
	f.lastArgs = []any{id, turn, item}
	return f.item, f.itemErr
}

func conversationHandler(f *fakeConversations) Handler {
	return Handler{Queries: queryStore{binding: fixtureBinding()}, Mutator: &mutationRecorder{}, Conversations: f}
}

// The three reads admit the operator and a coordinator the core resolved;
// every other operation stays the operator's alone, and a plain agent has none.
func TestConversationReadsAdmitOperatorAndCoordinatorOnly(t *testing.T) {
	arguments := map[string]string{
		"worker.turns":             `{"binding_id":"` + testBinding + `"}`,
		"worker.conversation":      `{"binding_id":"` + testBinding + `","limit":5}`,
		"worker.conversation-item": `{"binding_id":"` + testBinding + `","turn_key":"t","item_id":"i"}`,
	}
	for operation, args := range arguments {
		for role, want := range map[string]string{"operator": "succeeded", "coordinator": "succeeded", "agent": "failed"} {
			t.Run(operation+"/"+role, func(t *testing.T) {
				value := command(operation, false, args)
				value.RequesterRole = role
				outcome := conversationHandler(&fakeConversations{item: history.Item{ID: "i", Kind: history.KindAssistant}}).Handle(authorizedContext(), value)
				if outcome.Terminal != want || (want == "failed" && outcome.Code != "forbidden") {
					t.Fatalf("outcome = %+v", outcome)
				}
			})
		}
	}
	for _, other := range []string{"worker.list", "worker.inspect", "controller.stop-task"} {
		value := command(other, other == "controller.stop-task", `{"binding_id":"`+testBinding+`"}`)
		value.RequesterRole = "coordinator"
		if outcome := conversationHandler(&fakeConversations{}).Handle(authorizedContext(), value); outcome.Code != "forbidden" {
			t.Errorf("%s as coordinator = %+v", other, outcome)
		}
	}
}

func TestConversationReadsValidateArgumentsAndMapFailures(t *testing.T) {
	handler := conversationHandler(&fakeConversations{})
	for name, args := range map[string]string{
		"extra":    `{"binding_id":"` + testBinding + `","x":1}`,
		"limit 0":  `{"binding_id":"` + testBinding + `","limit":0}`,
		"limit 51": `{"binding_id":"` + testBinding + `","limit":51}`,
		"cursor":   `{"binding_id":"` + testBinding + `","cursor":""}`,
		"binding":  `{"binding_id":"nope"}`,
		"null":     `{"binding_id":"` + testBinding + `","limit":null}`,
	} {
		for _, operation := range []string{"worker.turns", "worker.conversation"} {
			if outcome := handler.Handle(authorizedContext(), command(operation, false, args)); outcome.Code != "invalid_arguments" {
				t.Errorf("%s %s = %+v", operation, name, outcome)
			}
		}
	}
	if outcome := handler.Handle(authorizedContext(), command("worker.conversation-item", false, `{"binding_id":"`+testBinding+`","turn_key":"","item_id":"i"}`)); outcome.Code != "invalid_arguments" {
		t.Errorf("empty turn key = %+v", outcome)
	}
	for err, want := range map[error]string{
		store.ErrNotFound:             "binding_not_found",
		conversation.ErrInvalidCursor: "invalid_arguments",
		conversation.ErrNoReader:      "unsupported_operation",
		errors.New("disk"):            "internal_error",
	} {
		outcome := conversationHandler(&fakeConversations{err: err}).Handle(authorizedContext(), command("worker.conversation", false, `{"binding_id":"`+testBinding+`"}`))
		if outcome.Code != want {
			t.Errorf("%v = %+v, want %s", err, outcome, want)
		}
	}
	missing := Handler{Queries: queryStore{binding: fixtureBinding()}, Mutator: &mutationRecorder{}}
	if outcome := missing.Handle(authorizedContext(), command("worker.turns", false, `{"binding_id":"`+testBinding+`"}`)); outcome.Code != "unsupported_operation" {
		t.Errorf("without a service = %+v", outcome)
	}
	wrongVersion := command("worker.turns", false, `{"binding_id":"`+testBinding+`"}`)
	wrongVersion.OperationVersion = 2
	if outcome := handler.Handle(authorizedContext(), wrongVersion); outcome.Code != "unsupported_operation" {
		t.Errorf("version = %+v", outcome)
	}
	destructive := command("worker.turns", true, `{"binding_id":"`+testBinding+`"}`)
	if outcome := handler.Handle(authorizedContext(), destructive); outcome.Code != "invalid_command" {
		t.Errorf("destructive flag = %+v", outcome)
	}
}

// An item the reader cannot give is a result that says why; one the harness
// does not have is a failure; none of them is an empty item.
func TestConversationItemAnswers(t *testing.T) {
	args := `{"binding_id":"` + testBinding + `","turn_key":"t","item_id":"i"}`
	whole := history.Item{ID: "i", Kind: history.KindAssistant, Text: &history.Excerpt{Text: "all of it", Bytes: 9}}
	cases := []struct {
		name   string
		itemEr error
		check  func(ItemResult) bool
		code   string
	}{
		{"whole", nil, func(r ItemResult) bool {
			return r.Item != nil && r.Item.Text.Text == "all of it" && r.TooLarge == nil && r.Unavailable == nil
		}, ""},
		{"too large", history.ItemTooLarge{Bytes: 500, Budget: 100}, func(r ItemResult) bool {
			return r.Item == nil && r.TooLarge != nil && r.TooLarge.Bytes == 500 && r.TooLarge.Budget == 100
		}, ""},
		{"unavailable", history.UnavailableError{Unavailable: history.Unavailable{Code: history.WorkerNotRunning, Summary: "stopped"}}, func(r ItemResult) bool {
			return r.Item == nil && r.Unavailable != nil && r.Unavailable.Code == history.WorkerNotRunning
		}, ""},
		{"not found", history.ErrItemNotFound, nil, "item_not_found"},
		{"other", errors.New("boom"), nil, "internal_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcome := conversationHandler(&fakeConversations{item: whole, itemErr: tc.itemEr}).Handle(authorizedContext(), command("worker.conversation-item", false, args))
			if tc.code != "" {
				if outcome.Code != tc.code {
					t.Fatalf("outcome = %+v", outcome)
				}
				return
			}
			result, ok := outcome.Result.(ItemResult)
			if outcome.Terminal != "succeeded" || !ok || !tc.check(result) || result.BindingID != testBinding || result.TurnKey != "t" {
				t.Fatalf("outcome = %+v", outcome)
			}
		})
	}
}

func manifestResultSchema(t *testing.T, operation string) *jsonschema.Resolved {
	t.Helper()
	data, err := os.ReadFile("../../manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Operations []struct {
			ID           string          `json:"id"`
			ResultSchema json.RawMessage `json:"result_schema"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	for _, op := range manifest.Operations {
		if op.ID != operation {
			continue
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(op.ResultSchema, &schema); err != nil {
			t.Fatal(err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	t.Fatalf("operation %s is not in the manifest", operation)
	return nil
}

func validateAgainst(t *testing.T, resolved *jsonschema.Resolved, value any) {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var generic any
	if err := json.Unmarshal(encoded, &generic); err != nil {
		t.Fatal(err)
	}
	if err := resolved.Validate(generic); err != nil {
		t.Fatalf("result does not satisfy the published schema: %v\n%s", err, encoded)
	}
}

// What the operations return is what the manifest's result schemas publish,
// including every item kind, every unavailable form and a direct message whose
// delivery is uncertain. The core validates results against those schemas.
func TestOperationResultsSatisfyThePublishedSchemas(t *testing.T) {
	now := time.Now().UTC()
	exit := 0
	nativeTurn := history.Turn{
		Key: "k", NativeTurnID: "k", Running: true, NativeTerminal: "failed/usageLimitExceeded", Notes: []string{"reply_answers_inputs_together"},
		StartedAt: &now, EndedAt: &now,
		Inputs: []history.Input{{Keys: []string{"inp_x", "chat_y"}, At: &now, Self: true}},
		Items: []history.Item{
			{ID: "1", Kind: history.KindPrompt, At: &now, Text: &history.Excerpt{Text: "hi", Bytes: 2}, DisplayText: &history.Excerpt{Text: "hi", Bytes: 2}, HeaderUnmatched: true},
			{ID: "2", Kind: history.KindTool, Live: true, Tool: &history.Tool{Name: "shell", Status: "running", Arguments: &history.Excerpt{Text: "{}", Bytes: 2}, Result: &history.Excerpt{Truncated: true, Bytes: 9}, ExitCode: &exit}},
			{ID: "3", Kind: history.KindEmptyReply, Derived: true},
			{ID: "4", Kind: history.KindCancelled}, {ID: "5", Kind: history.KindError}, {ID: "6", Kind: history.KindAssistant},
		},
	}
	record := turnlog.Turn{Seq: 1, TurnID: "trn_00000000000000000000000001", Trigger: turnlog.TriggerDirect, DirectMessageID: "chat_00000000000000000000000001",
		NativeInputID: "inp_00000000000000000000000001", AuthorMemberID: "mem_a", NativeSessionID: "s", NativeKey: "k", NativeTurnID: "k", TextSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		State: turnlog.StateSubmitted, Error: turnlog.DeliveryUncertain, CreatedAt: now, SubmittedAt: &now, StartedAt: &now,
		ControlEvents: []turnlog.ControlEvent{{Kind: "stop_task", At: now, Result: "requested"}}}
	fs := &fakeStoreForSchema{record: record}
	service := conversation.Service{Store: fs, Readers: map[string]history.Reader{"codex-app-server": schemaReader{turn: nativeTurn}}}
	turns, err := service.Turns(context.Background(), "bnd_x", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	validateAgainst(t, manifestResultSchema(t, "worker.turns"), turns)
	page, err := service.Conversation(context.Background(), "bnd_x", 0, "")
	if err != nil || len(page.Entries) == 0 || page.Entries[0].Native == nil {
		t.Fatalf("%+v %v", page, err)
	}
	validateAgainst(t, manifestResultSchema(t, "worker.conversation"), page)
	unavailable := conversation.Service{Store: fs, Readers: map[string]history.Reader{"codex-app-server": schemaReader{unavailable: &history.Unavailable{Code: history.WorkerNotRunning, Summary: "stopped"}}}}
	page, err = unavailable.Conversation(context.Background(), "bnd_x", 0, "")
	if err != nil || page.History.Available {
		t.Fatalf("%+v %v", page, err)
	}
	validateAgainst(t, manifestResultSchema(t, "worker.conversation"), page)
	// The check bites: a value the schema does not allow is refused.
	if err := manifestResultSchema(t, "worker.turns").Validate(map[string]any{"binding_id": "bnd_x", "turns": []any{}, "next_cursor": nil, "unexpected": true}); err == nil {
		t.Fatal("the published schema accepted an unknown field")
	}
	itemSchema := manifestResultSchema(t, "worker.conversation-item")
	item := nativeTurn.Items[1]
	validateAgainst(t, itemSchema, ItemResult{BindingID: "bnd_x", TurnKey: "k", Item: &item})
	validateAgainst(t, itemSchema, ItemResult{BindingID: "bnd_x", TurnKey: "k", TooLarge: &TooLarge{Bytes: 5, Budget: 1}})
	validateAgainst(t, itemSchema, ItemResult{BindingID: "bnd_x", TurnKey: "k", Unavailable: &history.Unavailable{Code: history.NotLoaded, Summary: "x"}})
}

type fakeStoreForSchema struct{ record turnlog.Turn }

func (f *fakeStoreForSchema) Get(context.Context, string) (store.Binding, error) {
	return store.Binding{ID: "bnd_x", AdapterID: "codex-app-server", NativeLocator: "s"}, nil
}
func (f *fakeStoreForSchema) ListTurns(context.Context, string, int64, int) ([]turnlog.Turn, error) {
	return []turnlog.Turn{f.record}, nil
}
func (f *fakeStoreForSchema) TurnsByKeys(context.Context, string, []string) ([]turnlog.Turn, error) {
	return []turnlog.Turn{f.record}, nil
}
func (f *fakeStoreForSchema) LogOnlyCandidates(context.Context, string, int64, int64, int) ([]turnlog.Turn, error) {
	return nil, nil
}
func (f *fakeStoreForSchema) AttemptStates(context.Context, []string) (map[string]string, error) {
	return map[string]string{f.record.TurnID: "uncertain"}, nil
}
func (f *fakeStoreForSchema) DirectPayloads(context.Context, []string) (map[string]store.DirectPayload, error) {
	return map[string]store.DirectPayload{}, nil
}
func (f *fakeStoreForSchema) CorrelateDirect(context.Context, string) error { return nil }

type schemaReader struct {
	turn        history.Turn
	unavailable *history.Unavailable
}

func (r schemaReader) Page(context.Context, history.Target, string, int, int) (history.Page, error) {
	if r.unavailable != nil {
		return history.Page{Unavailable: r.unavailable}, nil
	}
	return history.Page{Turns: []history.Turn{r.turn}}, nil
}
func (r schemaReader) Item(context.Context, history.Target, string, string, int64) (history.Item, error) {
	return history.Item{}, history.ErrItemNotFound
}
func (r schemaReader) Find(context.Context, history.Target, string, time.Time) (history.Finding, error) {
	return history.Finding{}, nil
}

type scriptedReader struct {
	finding history.Finding
	err     error
	target  history.Target
	key     string
	since   time.Time
}

func (r *scriptedReader) Page(context.Context, history.Target, string, int, int) (history.Page, error) {
	return history.Page{}, nil
}
func (r *scriptedReader) Item(context.Context, history.Target, string, string, int64) (history.Item, error) {
	return history.Item{}, nil
}
func (r *scriptedReader) Find(_ context.Context, target history.Target, key string, since time.Time) (history.Finding, error) {
	r.target, r.key, r.since = target, key, since
	return r.finding, r.err
}

// A restart settles an open record by looking its native key up in the
// recorded session: the end the history keeps becomes the record's terminal;
// a key that is absent from a session the worker has left is a replaced
// session; anything the reader could not read is "cannot tell".
func TestHistoryFinderAnswersFromTheReader(t *testing.T) {
	manager, bindingID := spawnedCodex(t)
	submitted := time.Now()
	turn := turnlog.Turn{BindingID: bindingID, NativeSessionID: nativeThread, NativeKey: "inp_00000000000000000000000000", SubmittedAt: &submitted}
	endedAt := submitted.Add(time.Second)
	cases := []struct {
		name     string
		adapter  string
		reader   *scriptedReader
		session  string
		want     func(turnlog.Finding) bool
		wantFail bool
	}{
		{"codex failed", codex.AdapterID, &scriptedReader{finding: history.Finding{Found: true, NativeTurnID: "t1", Ended: true, EndedAt: &endedAt, NativeTerminal: "failed/usageLimitExceeded"}}, nativeThread,
			func(f turnlog.Finding) bool {
				return f.Found && f.NativeTurnID == "t1" && f.Terminal != nil && f.Terminal.Disposition == turnlog.Failed && f.Terminal.NativeTerminal == "failed/usageLimitExceeded"
			}, false},
		{"opencode interrupted", "opencode-service", &scriptedReader{finding: history.Finding{Found: true, Ended: true, NativeTerminal: "interrupted"}}, nativeThread,
			func(f turnlog.Finding) bool {
				return f.Found && f.Terminal != nil && f.Terminal.Disposition == turnlog.Cancelled
			}, false},
		{"claude ended in history, no end value kept", claude.AdapterID, &scriptedReader{finding: history.Finding{Found: true, Ended: true}}, nativeThread,
			func(f turnlog.Finding) bool {
				return f.Found && f.Terminal != nil && f.Terminal.Disposition == turnlog.Unmapped && f.Terminal.NativeTerminal == "ended_in_history" && f.Terminal.Error != ""
			}, false},
		{"copilot found, still running", acp.AdapterID, &scriptedReader{finding: history.Finding{Found: true}}, nativeThread,
			func(f turnlog.Finding) bool { return f.Found && f.Terminal == nil }, false},
		{"absent, session unchanged", acp.AdapterID, &scriptedReader{}, nativeThread,
			func(f turnlog.Finding) bool { return !f.Found && f.Session == turnlog.SessionPresent }, false},
		{"absent, session replaced", acp.AdapterID, &scriptedReader{}, "another-session",
			func(f turnlog.Finding) bool { return !f.Found && f.Session == turnlog.SessionReplaced }, false},
		{"gone", codex.AdapterID, &scriptedReader{finding: history.Finding{Gone: true}}, nativeThread,
			func(f turnlog.Finding) bool { return !f.Found && f.Session == turnlog.SessionGone }, false},
		{"unavailable", codex.AdapterID, &scriptedReader{finding: history.Finding{Unavailable: &history.Unavailable{Code: history.WorkerNotRunning, Summary: "stopped"}}}, nativeThread, nil, true},
		{"read error", codex.AdapterID, &scriptedReader{err: errors.New("boom")}, nativeThread, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			finder := readerFinder{manager: manager, adapter: tc.adapter, reader: tc.reader}
			current := turn
			current.NativeSessionID = tc.session
			found, err := finder.Find(authorizedContext(), current)
			if tc.wantFail {
				if err == nil {
					t.Fatalf("a reader that could not tell settled: %+v", found)
				}
				return
			}
			if err != nil || !tc.want(found) {
				t.Fatalf("finding = %+v %v", found, err)
			}
			if tc.reader.key != turn.NativeKey || tc.reader.target.NativeSessionID != tc.session || tc.reader.since.IsZero() {
				t.Fatalf("reader asked for %q %+v since %v", tc.reader.key, tc.reader.target, tc.reader.since)
			}
		})
	}
	// A record without any native key cannot be looked up.
	if _, err := (readerFinder{manager: manager, adapter: codex.AdapterID, reader: &scriptedReader{}}).Find(authorizedContext(), turnlog.Turn{BindingID: bindingID}); err == nil {
		t.Fatal("a keyless record was looked up")
	}
}

// Codex and OpenCode are read through the live worker only; with none running
// the readers say so and the manager starts nothing.
func TestHistorySourcesAreLiveWorkersOnly(t *testing.T) {
	manager, bindingID := spawnedCodex(t)
	readers := manager.HistoryReaders(HistoryLocations{ClaudeConfigDir: func() string { return t.TempDir() }, CopilotHome: func() string { return t.TempDir() }})
	for _, adapter := range []string{claude.AdapterID, acp.AdapterID, codex.AdapterID, managedopencode.AdapterID} {
		if readers[adapter] == nil {
			t.Fatalf("no reader for %s", adapter)
		}
	}
	if _, ok := manager.codexHistorySource("bnd_unknown"); ok {
		t.Fatal("a source for a worker that is not running")
	}
	if _, ok := manager.openCodeHistorySource("bnd_unknown"); ok {
		t.Fatal("a source for an OpenCode worker that is not running")
	}
	service := manager.NewConversationService(readers)
	page, err := service.Conversation(authorizedContext(), bindingID, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	// The spawned fixture worker's controller is a fake that is not a history
	// source: the history is reported unavailable, never as an empty conversation.
	if page.History.Available && len(page.Entries) == 0 {
		t.Fatalf("an unreadable history was returned as empty: %+v", page)
	}
}

func historyBinding(t *testing.T, manager *NativeManager, command, adapter, namespace, session string) string {
	t.Helper()
	profile := json.RawMessage(`{"model":"m","reasoning_effort":"low","sandbox":"danger-full-access"}`)
	binding, _, _, err := manager.store.CreateSpawn(authorizedContext(), store.SpawnRequest{CommandID: command, InputDigest: strings.Repeat("a", 64), ProfileID: "default",
		AdapterID: adapter, AdapterVersion: "fixture", SubjectNamespace: namespace, ProfileSnapshot: profile})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.store.Advance(authorizedContext(), command, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := manager.store.SetNativeIdentity(authorizedContext(), command, namespace, session); err != nil {
		t.Fatal(err)
	}
	return binding.ID
}

func submitRecord(t *testing.T, manager *NativeManager, bindingID, session string, trigger turnlog.Trigger, key string) string {
	t.Helper()
	digest, size := turnlog.Digest("text " + key)
	sub := turnlog.Submission{BindingID: bindingID, NativeSessionID: session, Trigger: trigger, NativeKey: key, TextSHA256: digest, TextBytes: size}
	switch trigger {
	case turnlog.TriggerOnboarding:
		sub.OnboardingCorrelation = key
	default:
		if strings.HasPrefix(key, "inp_") {
			sub.NativeInputID = key
		}
	}
	id, err := manager.store.Submit(authorizedContext(), sub)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// After a restart a Claude or Copilot turn whose history shows it ended but
// keeps no end value is settled as unmapped, with the evidence named, never as
// completed; a terminal the live capture already recorded is kept; a turn the
// history shows still running stays open.
func TestRestartSettlesTurnsEndedInClaudeAndCopilotHistoryAsUnmapped(t *testing.T) {
	manager, _, _ := nativeManagerFixture(t)
	ctx := authorizedContext()
	const claudeSession = "b5bb26b2-45c8-4607-9ddd-85c67290e225"
	const copilotSession = "22222222-2222-4222-8222-222222222222"
	claudeDir, copilotDir := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(claudeDir, "projects", "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../history/claudehistory/testdata/probe-interrupt.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "projects", "p", claudeSession+".jsonl"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(copilotDir, "session-state", copilotSession), 0o755); err != nil {
		t.Fatal(err)
	}
	copilotData, err := os.ReadFile("../history/copilothistory/testdata/onboarding-then-wake.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	// The onboarding prompt of the fixture carries the correlation marker.
	const correlation = "teamup-copilot-onboarding:cmd_restart"
	copilotData = []byte(shiftTimestamps(t, string(copilotData), time.Now().Add(time.Second)))
	lines := strings.Split(string(copilotData), "\n")
	lines[0] = strings.Replace(lines[0], `"content":"Call the status tool`, `"content":"`+copilotOnboardingMarker(correlation)+`\\nCall the status tool`, 1)
	if err := os.WriteFile(filepath.Join(copilotDir, "session-state", copilotSession, "events.jsonl"), []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}

	claudeBinding := historyBinding(t, manager, "cmd_claude_restart", claude.AdapterID, "claude", claudeSession)
	copilotBinding := historyBinding(t, manager, "cmd_copilot_restart", acp.AdapterID, "copilot", copilotSession)
	endedClaude := submitRecord(t, manager, claudeBinding, claudeSession, turnlog.TriggerWake, "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb")
	keptClaude := submitRecord(t, manager, claudeBinding, claudeSession, turnlog.TriggerWake, "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa")
	if err := manager.store.End(ctx, keptClaude, turnlog.Terminal{Disposition: turnlog.Cancelled, NativeTerminal: "error_during_execution/aborted_tools"}); err != nil {
		t.Fatal(err)
	}
	onboarding := submitRecord(t, manager, copilotBinding, copilotSession, turnlog.TriggerOnboarding, correlation)
	wake := submitRecord(t, manager, copilotBinding, copilotSession, turnlog.TriggerWake, "inp_ws80bzwtcaxwec69t2g4n35ayc")

	readers := manager.HistoryReaders(HistoryLocations{ClaudeConfigDir: func() string { return claudeDir }, CopilotHome: func() string { return copilotDir }})
	manager.UseHistoryReaders(readers)
	if err := manager.reconcileTurnLog(ctx); err != nil {
		t.Fatal(err)
	}
	for name, id := range map[string]string{"claude turn": endedClaude, "copilot onboarding": onboarding, "copilot wake": wake} {
		turn, err := manager.store.GetTurn(ctx, id)
		if err != nil || turn.State != turnlog.StateEnded || turn.Disposition != turnlog.Unmapped || turn.NativeTerminal != "ended_in_history" ||
			!strings.Contains(turn.Error, "does not keep") && !strings.Contains(turn.Error, "keeps no terminal value") {
			t.Fatalf("%s = %+v %v", name, turn, err)
		}
	}
	// The terminal the live capture already recorded is kept, not replaced.
	kept, err := manager.store.GetTurn(ctx, keptClaude)
	if err != nil || kept.Disposition != turnlog.Cancelled || kept.NativeTerminal != "error_during_execution/aborted_tools" {
		t.Fatalf("live terminal replaced: %+v %v", kept, err)
	}
	// A second pass changes nothing.
	if err := manager.reconcileTurnLog(ctx); err != nil {
		t.Fatal(err)
	}
	if again, _ := manager.store.GetTurn(ctx, endedClaude); again.Disposition != turnlog.Unmapped {
		t.Fatalf("%+v", again)
	}
}

// Copilot's onboarding prompt names the correlation the turn is keyed by, on
// its first line, where the history reader finds it.
func TestCopilotOnboardingMarkerIsTheCorrelationOfTheRecord(t *testing.T) {
	correlation := "teamup-copilot-onboarding:" + testCommand
	marker := copilotOnboardingMarker(correlation)
	if marker != "[Teamup onboarding teamup-copilot-onboarding:"+testCommand+"]" {
		t.Fatalf("marker = %q", marker)
	}
}

// shiftTimestamps moves a recorded history so that it begins at start, keeping
// the distances between its records: the records of a test are made now.
func shiftTimestamps(t *testing.T, data string, start time.Time) string {
	t.Helper()
	pattern := regexp.MustCompile(`"timestamp":"([^"]+)"`)
	var first time.Time
	for _, m := range pattern.FindAllStringSubmatch(data, -1) {
		at, err := time.Parse(time.RFC3339Nano, m[1])
		if err != nil {
			t.Fatal(err)
		}
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	delta := start.Sub(first)
	return pattern.ReplaceAllStringFunc(data, func(match string) string {
		at, _ := time.Parse(time.RFC3339Nano, pattern.FindStringSubmatch(match)[1])
		return `"timestamp":"` + at.Add(delta).UTC().Format("2006-01-02T15:04:05.000Z") + `"`
	})
}
