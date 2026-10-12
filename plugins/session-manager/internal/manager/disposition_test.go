package manager

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

// fakeDisposer is a Codex runtime whose cleanup connections are scripted:
// effect errors in order, and whether an observation proves the action.
type fakeDisposer struct {
	CodexRuntime
	t        *testing.T
	manager  *NativeManager
	mu       sync.Mutex
	effects  []error
	proves   []bool
	calls    int
	observes int
	stores   []string
}

func (runtime *fakeDisposer) Prepare(profile config.Profile) (config.Profile, error) {
	return profile, nil
}

func (runtime *fakeDisposer) ConnectDisposition(_ context.Context, _ config.Profile, nativeStore, _ string) (DispositionConnection, error) {
	runtime.mu.Lock()
	runtime.stores = append(runtime.stores, nativeStore)
	runtime.mu.Unlock()
	observer := runtime.manager.processObserver
	if err := os.MkdirAll(filepath.Join(observer.ProcRoot, "301"), 0o700); err != nil {
		runtime.t.Fatal(err)
	}
	writeControllerStat(runtime.t, observer, 900)
	return &fakeConnection{runtime: runtime, done: make(chan struct{})}, nil
}

type fakeConnection struct {
	runtime *fakeDisposer
	done    chan struct{}
	once    sync.Once
}

func (connection *fakeConnection) Close(context.Context) error {
	connection.once.Do(func() { close(connection.done) })
	return nil
}
func (connection *fakeConnection) Done() <-chan struct{} { return connection.done }
func (connection *fakeConnection) ProcessID() int        { return 301 }
func (connection *fakeConnection) Effect(context.Context, string, string) error {
	runtime := connection.runtime
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.calls++
	if len(runtime.effects) == 0 {
		return nil
	}
	err := runtime.effects[0]
	runtime.effects = runtime.effects[1:]
	return err
}
func (connection *fakeConnection) Observe(context.Context, string, string) (bool, map[string]any, error) {
	runtime := connection.runtime
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.observes++
	if len(runtime.proves) == 0 {
		return false, nil, nil
	}
	proved := runtime.proves[0]
	runtime.proves = runtime.proves[1:]
	return proved, map[string]any{"scripted": proved}, nil
}

const disposeStore = "/fixture/dispose-codex-home"
const disposeThread = "0199a213-81c0-7800-8aa1-bbab2a035b77"

// disposalManager is a removal manager whose Codex route has a verified,
// fake-backed disposition, and whose cleanup processes stop on signal.
func disposalManager(t *testing.T, verified bool) (*NativeManager, *store.Store, *fakeHolds, *fakeControlCore, *fakeDisposer) {
	t.Helper()
	manager, state, holds, core := removalManager(t)
	manager.processObserver = processObserverFixture(t)
	manager.processObserver.SignalGroup = func(int, syscall.Signal) error {
		return os.RemoveAll(filepath.Join(manager.processObserver.ProcRoot, "301"))
	}
	runtime := &fakeDisposer{t: t, manager: manager}
	manager.runtime = runtime
	manager.config = config.Document{ReconciliationInitialBackoff: "1ns", ReconciliationMaxBackoff: "1ns"}
	if verified {
		state.SetDispositionSupport(func(string, string) bool { return true })
	}
	return manager, state, holds, core, runtime
}

// ownedCodexWorker spawns a managed Codex worker whose snapshot records its
// store; its locator claims the conversation.
func ownedCodexWorker(t *testing.T, state *store.Store, command string) store.Binding {
	t.Helper()
	ctx := context.Background()
	snapshot, err := encodeCodexProfileSnapshot(config.Profile{Adapter: config.CodexAdapterID, Model: "luna", ReasoningEffort: "low", Sandbox: "danger-full-access"}, "", disposeStore)
	if err != nil {
		t.Fatal(err)
	}
	request := holdsSpawn(command)
	request.ProfileSnapshot = snapshot
	if _, _, _, err := state.CreateSpawn(ctx, request); err != nil {
		t.Fatal(err)
	}
	if err := state.Advance(ctx, command, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := state.SetNativeIdentity(ctx, command, "codex", disposeThread); err != nil {
		t.Fatal(err)
	}
	member := "member-" + command
	b, err := state.Complete(ctx, command, "succeeded", store.Patch{MemberID: &member, Result: json.RawMessage(`{"ok":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func removeConversation(t *testing.T, manager *NativeManager, command string, b store.Binding, conversation string) {
	t.Helper()
	confirm := map[string]string{"archive": operations.ArchiveConversationConfirmation, "delete": operations.DeleteConversationConfirmation}[conversation]
	outcome := manager.Remove(context.Background(), RemoveRequest{CommandID: command, InputDigest: "digest-" + command,
		Input: operations.RemoveInput{BindingID: b.ID, ExpectedRevision: b.Revision, Conversation: conversation, Confirm: confirm}})
	if outcome.Terminal != "succeeded" {
		t.Fatalf("remove = %+v", outcome)
	}
}

func controlResult(t *testing.T, state *store.Store, controlID string) (store.BindingControl, RemovalResult) {
	t.Helper()
	control, _, err := state.BindingControl(context.Background(), controlID)
	if err != nil {
		t.Fatal(err)
	}
	var result RemovalResult
	if len(control.Result) != 0 {
		if err := json.Unmarshal(control.Result, &result); err != nil {
			t.Fatal(err)
		}
	}
	return control, result
}

// A verified delete runs over a cleanup connection on the captured store
// after the worker is stopped, is proved, finishes cleaned and deleted, and
// its connection settles and releases its hold.
func TestDeleteRunsOverACleanupConnectionToProof(t *testing.T) {
	ctx := context.Background()
	manager, state, holds, _, runtime := disposalManager(t, true)
	b := ownedCodexWorker(t, state, "cmd_dispose_delete")
	runtime.proves = []bool{true}
	removeConversation(t, manager, "cmd_0123456789abcdefghjkmnpq01", b, "delete")
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, result := controlResult(t, state, "ctl_0123456789abcdefghjkmnpq01")
	if control.State != "released" || control.Outcome != "cleaned" || result.NativeSession.State != "deleted" || result.Deletion != "performed" {
		t.Fatalf("delete = %+v %+v", control, result)
	}
	if runtime.calls != 1 || len(runtime.stores) != 1 || runtime.stores[0] != disposeStore {
		t.Fatalf("effects=%d stores=%v", runtime.calls, runtime.stores)
	}
	if o, found, _ := state.OwnershipOf(ctx, b.ID); !found || o.State != store.OwnershipDeleted {
		t.Fatalf("ownership = %+v %v", o, found)
	}
	if open, _ := state.OpenInspections(ctx); len(open) != 0 {
		t.Fatalf("cleanup connection unsettled: %+v", open)
	}
	for id, open := range holds.open {
		if open {
			t.Fatalf("hold %s left open", id)
		}
	}
}

// A lost delete reply is never resent: later passes only observe until the
// proof arrives.
func TestLostDeleteReplyIsOnlyObserved(t *testing.T) {
	ctx := context.Background()
	manager, state, _, _, runtime := disposalManager(t, true)
	b := ownedCodexWorker(t, state, "cmd_dispose_lost")
	runtime.effects = []error{errors.New("response was lost")}
	runtime.proves = []bool{false, true}
	removeConversation(t, manager, "cmd_0123456789abcdefghjkmnpq02", b, "delete")
	_ = manager.RunRemovalPass(ctx)
	if control, _ := controlResult(t, state, "ctl_0123456789abcdefghjkmnpq02"); control.State != "pending" {
		t.Fatalf("after the lost reply = %+v", control)
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, result := controlResult(t, state, "ctl_0123456789abcdefghjkmnpq02")
	if control.State != "released" || result.NativeSession.State != "deleted" || runtime.calls != 1 || runtime.observes != 2 {
		t.Fatalf("control=%+v result=%+v effects=%d observes=%d", control, result, runtime.calls, runtime.observes)
	}
}

// A definite no-effect is not_performed: the conversation keeps its owner
// state, and the removal finishes partial.
func TestDefiniteNoEffectDeleteIsNotPerformed(t *testing.T) {
	ctx := context.Background()
	manager, state, _, _, runtime := disposalManager(t, true)
	b := ownedCodexWorker(t, state, "cmd_dispose_noeffect")
	runtime.effects = []error{ErrDispositionNotPerformed}
	removeConversation(t, manager, "cmd_0123456789abcdefghjkmnpq03", b, "delete")
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, result := controlResult(t, state, "ctl_0123456789abcdefghjkmnpq03")
	if control.Outcome != "partial" || result.NativeSession.State != "not_performed" || runtime.observes != 0 {
		t.Fatalf("control=%+v result=%+v observes=%d", control, result, runtime.observes)
	}
	if o, _, _ := state.OwnershipOf(ctx, b.ID); o.State == store.OwnershipDeleting || o.State == store.OwnershipDeleted {
		t.Fatalf("ownership after no-effect = %+v", o)
	}
}

// Without a verified route, a requested delete keeps the conversation,
// launches nothing, and ends partial with the refusal.
func TestUnverifiedDeleteKeepsTheConversation(t *testing.T) {
	ctx := context.Background()
	manager, state, _, _, runtime := disposalManager(t, false)
	b := ownedCodexWorker(t, state, "cmd_dispose_unverified")
	removeConversation(t, manager, "cmd_0123456789abcdefghjkmnpq04", b, "delete")
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, result := controlResult(t, state, "ctl_0123456789abcdefghjkmnpq04")
	if control.Outcome != "partial" || result.NativeSession.State != "retained" || result.Deletion != "unsupported" || len(runtime.stores) != 0 {
		t.Fatalf("control=%+v result=%+v launches=%d", control, result, len(runtime.stores))
	}
	if o, _, _ := state.OwnershipOf(ctx, b.ID); o.State != store.OwnershipReleased {
		t.Fatalf("kept conversation = %+v", o)
	}
}

// Keep, then a confirmed delete upgrade: revision 2 runs the delete under
// its own hold; revision 1 stays kept.
func TestKeepThenDeleteUpgrade(t *testing.T) {
	ctx := context.Background()
	manager, state, holds, _, runtime := disposalManager(t, true)
	b := ownedCodexWorker(t, state, "cmd_dispose_upgrade")
	removeConversation(t, manager, "cmd_0123456789abcdefghjkmnpq05", b, "keep")
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	o, _, _ := state.OwnershipOf(ctx, b.ID)
	if o.State != store.OwnershipReleased {
		t.Fatalf("keep = %+v", o)
	}
	runtime.proves = []bool{true}
	outcome := manager.Remove(ctx, RemoveRequest{CommandID: "cmd_0123456789abcdefghjkmnpq06", InputDigest: "digest-upgrade",
		Input: operations.RemoveInput{BindingID: b.ID, ExpectedRevision: b.Revision, Conversation: "delete", Confirm: operations.DeleteConversationConfirmation,
			ConfirmUpgrade: &operations.UpgradeInput{ControlID: "ctl_0123456789abcdefghjkmnpq05", Revision: 1, OwnershipRevision: o.Revision, AcknowledgeExternalUse: true}}})
	if outcome.Terminal != "succeeded" || outcome.Result.(map[string]any)["revision"] != int64(2) {
		t.Fatalf("upgrade = %+v", outcome)
	}
	if !holds.isOpen("ctl:ctl_0123456789abcdefghjkmnpq05:r2") {
		t.Fatal("the upgrade revision has no hold of its own")
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	control, result := controlResult(t, state, "ctl_0123456789abcdefghjkmnpq05")
	if control.Revision != 2 || control.State != "released" || result.NativeSession.State != "deleted" {
		t.Fatalf("upgrade result = %+v %+v", control, result)
	}
	if holds.isOpen("ctl:ctl_0123456789abcdefghjkmnpq05:r2") {
		t.Fatal("the upgrade hold was not released")
	}
}

// D9 closing only the conversation's link leaves its unsettled connection
// pending: the revision does not finish until that settles or is closed.
func TestClosingOnlyTheConversationLinkKeepsTheConnectionPending(t *testing.T) {
	ctx := context.Background()
	manager, state, _, _, runtime := disposalManager(t, true)
	b := ownedCodexWorker(t, state, "cmd_dispose_d9")
	runtime.effects = []error{errors.New("response was lost")}
	manager.processObserver.SignalGroup = func(int, syscall.Signal) error { return syscall.EPERM } // the connection survives
	removeConversation(t, manager, "cmd_0123456789abcdefghjkmnpq07", b, "delete")
	_ = manager.RunRemovalPass(ctx)
	links, err := state.ObligationLinks(ctx, "ctl_0123456789abcdefghjkmnpq07", 1)
	if err != nil {
		t.Fatal(err)
	}
	var native, connection string
	for _, link := range links {
		switch link.Kind {
		case store.ResourceNativeSession:
			native = link.ResourceID
		case store.ResourceInspection:
			connection = link.ResourceID
		}
	}
	if native == "" || connection == "" {
		t.Fatalf("links = %+v", links)
	}
	if err := state.CloseUnresolved(ctx, "ctl_0123456789abcdefghjkmnpq07", 1, native, store.CloseUnresolvedConfirmation); err != nil {
		t.Fatal(err)
	}
	_ = manager.RunRemovalPass(ctx)
	if control, _ := controlResult(t, state, "ctl_0123456789abcdefghjkmnpq07"); control.State != "pending" {
		t.Fatalf("closing the conversation link finished the revision with its connection unsettled: %+v", control)
	}
	// Each exact link is closed on its own: the connection and its captured
	// process are separate items.
	links, err = state.ObligationLinks(ctx, "ctl_0123456789abcdefghjkmnpq07", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link.Disposition == "pending" {
			if err := state.CloseUnresolved(ctx, "ctl_0123456789abcdefghjkmnpq07", 1, link.ResourceID, store.CloseUnresolvedConfirmation); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := manager.RunRemovalPass(ctx); err != nil {
		t.Fatal(err)
	}
	if control, _ := controlResult(t, state, "ctl_0123456789abcdefghjkmnpq07"); control.State != "released" || control.Outcome != "partial" {
		t.Fatalf("after closing both = %+v", control)
	}
}

// Only probe-verified routes on their probed versions are supported.
func TestVerifiedDispositionIsVersionMatched(t *testing.T) {
	versions := map[string]string{config.CodexAdapterID: "codex-cli 0.162.1", config.OpenCodeAdapterID: "opencode v2.0.22"}
	installed := func(adapter string) string { return versions[adapter] }
	for _, c := range []struct {
		adapter, conversation string
		want                  bool
	}{
		{config.CodexAdapterID, store.ConversationArchive, true},
		{config.CodexAdapterID, store.ConversationDelete, false},
		{config.OpenCodeAdapterID, store.ConversationDelete, true},
		{config.OpenCodeAdapterID, store.ConversationArchive, false},
		{config.ClaudeAdapterID, store.ConversationDelete, false},
	} {
		if got := VerifiedDisposition(c.adapter, c.conversation, installed); got != c.want {
			t.Errorf("%s %s = %v", c.adapter, c.conversation, got)
		}
	}
	versions[config.CodexAdapterID] = "codex-cli 0.163.0"
	if VerifiedDisposition(config.CodexAdapterID, store.ConversationArchive, installed) {
		t.Error("an unprobed Codex version was supported")
	}
}

// A version check that outlives its deadline returns at once, kills its
// whole process group (including a child holding the output pipe), and no
// cleanup controller is launched after it.
func TestHarnessVersionTimeoutLeavesNoProcess(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "child-alive")
	binary := filepath.Join(dir, "hung-codex")
	script := "#!/bin/sh\n(/bin/sleep 30; touch " + marker + ") &\n/bin/sleep 30\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	launches := 0
	runtime := &LocalCodexRuntime{launchStdio: func(ctx context.Context, _ codex.LaunchOptions) (*codex.Controller, error) {
		launches++
		return nil, ctx.Err()
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := runtime.ConnectDisposition(ctx, config.Profile{CodexBinary: binary, TeamupBinary: "/bin/true"}, dir, ""); err == nil {
		t.Fatal("a timed-out version check connected")
	}
	if elapsed := time.Since(start); elapsed > time.Second || launches != 0 {
		t.Fatalf("elapsed=%v launches=%d", elapsed, launches)
	}
	if out, _ := exec.Command("pgrep", "-f", binary).Output(); len(out) != 0 {
		t.Fatalf("version check processes survived: %s", out)
	}
}
