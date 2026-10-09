package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestReleasedCodexBindingReacquiresFromCurrentRoomAfterMove(t *testing.T) {
	for _, move := range []string{"whole-project", "teamup-only"} {
		t.Run(move, func(t *testing.T) {
			base := t.TempDir()
			first, second := filepath.Join(base, "first"), filepath.Join(base, "second")
			active := filepath.Join(first, ".teamup", "plugin-config", "teamup.session-manager", "active")
			if err := os.MkdirAll(active, 0o700); err != nil {
				t.Fatal(err)
			}
			settings := []byte(`{"format_version":1,"profiles":{"default":{"adapter":"codex-app-server","model":"fixture-model","reasoning_effort":"low","sandbox":"danger-full-access","approval_policy":"never"}}}`)
			if err := os.WriteFile(filepath.Join(active, "session-manager.json"), settings, 0o600); err != nil {
				t.Fatal(err)
			}
			before, err := config.Load(active)
			if err != nil {
				t.Fatal(err)
			}
			state, err := store.Open(context.Background(), before.StatePath, "prj_0123456789abcdefghjkmnpqrs")
			if err != nil {
				t.Fatal(err)
			}
			firstRuntime := &fakeRuntime{}
			firstManager, err := NewNativeManager(state, before, firstRuntime)
			if err != nil {
				t.Fatal(err)
			}
			firstManager.SetControlOwnerClient(newFakeControlOwnerClient())
			firstManager.processObserver = processObserverFixture(t)
			firstRuntime.onLaunch = fakeProcessLauncher(t, firstManager)
			created := successfulProjection(t, firstManager.Spawn(context.Background(), SpawnRequest{
				CommandID: "cmd_relocation_spawn", InputDigest: testDigest(move + "-spawn"),
				Input: operations.SpawnInput{HarnessID: "codex", ProfileID: "default"},
			}))
			released := successfulProjection(t, firstManager.Mutate(context.Background(), MutationRequest{
				CommandID: "cmd_relocation_release", InputDigest: testDigest(move + "-release"),
				Operation: "controller.release", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: created.Revision},
			}))
			if err := firstManager.CloseOwned(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := state.Close(); err != nil {
				t.Fatal(err)
			}
			if move == "teamup-only" {
				if err := os.MkdirAll(second, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(filepath.Join(first, ".teamup"), filepath.Join(second, ".teamup")); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Rename(first, second); err != nil {
				t.Fatal(err)
			}
			movedActive := filepath.Join(second, ".teamup", "plugin-config", "teamup.session-manager", "active")
			after, err := config.Load(movedActive)
			if err != nil {
				t.Fatal(err)
			}
			movedState, err := store.Open(context.Background(), after.StatePath, "prj_0123456789abcdefghjkmnpqrs")
			if err != nil {
				t.Fatal(err)
			}
			defer movedState.Close()
			secondRuntime := &fakeRuntime{}
			secondManager, err := NewNativeManager(movedState, after, secondRuntime)
			if err != nil {
				t.Fatal(err)
			}
			secondManager.SetControlOwnerClient(firstManager.owners)
			secondManager.processObserver = processObserverFixture(t)
			secondRuntime.onLaunch = fakeProcessLauncher(t, secondManager)
			defer secondManager.CloseOwned(context.Background())
			if err := secondManager.ReconcileRestart(context.Background()); err != nil {
				t.Fatal(err)
			}
			acquired := successfulProjection(t, secondManager.Mutate(context.Background(), MutationRequest{
				CommandID: "cmd_relocation_acquire", InputDigest: testDigest(move + "-acquire"),
				Operation: "controller.acquire", Input: operations.MutationInput{BindingID: created.BindingID, ExpectedRevision: released.Revision},
			}))
			if acquired.BindingID != created.BindingID || acquired.MemberID == nil || created.MemberID == nil || *acquired.MemberID != *created.MemberID ||
				acquired.NativeConversationID == nil || created.NativeConversationID == nil || *acquired.NativeConversationID != *created.NativeConversationID {
				t.Fatalf("move changed worker identity: created=%+v acquired=%+v", created, acquired)
			}
			if len(secondRuntime.controllers) != 1 || secondRuntime.controllers[0].profile.Workspace != second || secondRuntime.controllers[0].resumeCalls != 1 {
				t.Fatalf("resume did not use the current room workspace: runtime=%+v", secondRuntime)
			}
		})
	}
}
