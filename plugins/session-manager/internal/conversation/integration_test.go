package conversation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/history/copilothistory"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/turnlog"
)

// A real store and a real file reader: a wake record is joined to the Copilot
// interaction that carries its input ID, the interaction nobody submitted
// through the manager is shown as the harness's own, and a rejected record
// that never reached the harness stays a separate entry.
func TestConversationOverARealStoreAndTheCopilotReader(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(ctx, filepath.Join(dir, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	const session = "22222222-2222-4222-8222-222222222222"
	profile := json.RawMessage(`{"model":"m","reasoning_effort":"low","sandbox":"danger-full-access"}`)
	binding, _, _, err := state.CreateSpawn(ctx, store.SpawnRequest{CommandID: "cmd_integration", InputDigest: strings.Repeat("a", 64), ProfileID: "default",
		AdapterID: "copilot-acp", AdapterVersion: "fixture", SubjectNamespace: "copilot", ProfileSnapshot: profile})
	if err != nil {
		t.Fatal(err)
	}
	if err = state.Advance(ctx, "cmd_integration", "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err = state.SetNativeIdentity(ctx, "cmd_integration", "copilot", session); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "session-state", session), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../history/copilothistory/testdata/onboarding-then-wake.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "session-state", session, "events.jsonl"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	const wakeInput = "inp_ws80bzwtcaxwec69t2g4n35ayc"
	digest, size := turnlog.Digest("wake")
	wake, err := state.Submit(ctx, turnlog.Submission{BindingID: binding.ID, NativeSessionID: session, Trigger: turnlog.TriggerWake,
		NativeInputID: wakeInput, NativeKey: wakeInput, TextSHA256: digest, TextBytes: size})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.End(ctx, wake, turnlog.Terminal{Disposition: turnlog.Completed, NativeTerminal: "end_turn"}); err != nil {
		t.Fatal(err)
	}
	rejected, err := state.Submit(ctx, turnlog.Submission{BindingID: binding.ID, NativeSessionID: session, Trigger: turnlog.TriggerWake,
		NativeInputID: "inp_00000000000000000000000000", NativeKey: "inp_00000000000000000000000000", TextSHA256: digest, TextBytes: size})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Reject(ctx, rejected, "native_busy"); err != nil {
		t.Fatal(err)
	}
	service := Service{Store: state, Readers: map[string]history.Reader{"copilot-acp": copilothistory.New(func() string { return home })}}
	page, err := service.Conversation(ctx, binding.ID, 0, "")
	if err != nil || !page.History.Available || page.NextCursor != nil {
		t.Fatalf("page = %+v %v", page, err)
	}
	var joined, self, logOnly int
	for _, entry := range page.Entries {
		switch entry.Source {
		case "joined":
			joined++
			if len(entry.Turns) != 1 || entry.Turns[0].TurnID != wake || entry.Trigger != "wake" || entry.Disposition != "completed" || entry.Native == nil || len(entry.Native.Items) == 0 {
				t.Fatalf("joined = %+v", entry)
			}
		case "native_only":
			self++
			if entry.Trigger != "self" || len(entry.Turns) != 0 {
				t.Fatalf("self = %+v", entry)
			}
		case "log_only":
			logOnly++
			if entry.Turns[0].TurnID != rejected || entry.Turns[0].RejectReason != "native_busy" || entry.Native != nil {
				t.Fatalf("log only = %+v", entry)
			}
		}
	}
	if joined != 1 || self != 1 || logOnly != 1 {
		t.Fatalf("joined=%d self=%d log_only=%d in %+v", joined, self, logOnly, page.Entries)
	}
	// With the history file gone the page says so and still shows both records.
	if err := os.RemoveAll(filepath.Join(home, "session-state")); err != nil {
		t.Fatal(err)
	}
	page, err = service.Conversation(ctx, binding.ID, 0, "")
	if err != nil || page.History.Available || page.History.Unavailable == nil || page.History.Unavailable.Code != history.FileMissing || len(page.Entries) != 2 {
		t.Fatalf("without the file: %+v %v", page, err)
	}
}
