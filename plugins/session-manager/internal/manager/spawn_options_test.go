package manager

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/operations"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestSpawnOptionsReadsExactCodexCatalogWithoutCreatingConversationOrProjectHook(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	workspace := t.TempDir()
	manager.config.Workspace = workspace
	bin := t.TempDir()
	path := filepath.Join(bin, "codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf 'codex-cli 0.154.0\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	outcome := manager.SpawnOptions(context.Background(), SpawnOptionsRequest{Input: operations.SpawnOptionsInput{HarnessID: "codex"}})
	if outcome.Terminal != "succeeded" {
		t.Fatalf("options=%+v", outcome)
	}
	result, ok := outcome.Result.(spawnOptionsResult)
	if !ok || len(result.Harnesses) != 1 || result.Harnesses[0].AvailabilityCode != "ready" ||
		result.Harnesses[0].ModelSelection != "catalog" || len(result.Harnesses[0].Models) == 0 ||
		result.Harnesses[0].DefaultModel != nil || result.Harnesses[0].DefaultReasoningEffort != nil ||
		result.Harnesses[0].Reason == nil {
		t.Fatalf("options=%+v", outcome.Result)
	}
	if runtime.launched != 1 || runtime.controllers[0].startCalls != 0 {
		t.Fatalf("options created a native conversation: %+v", runtime.controllers[0])
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".codex")); !os.IsNotExist(err) {
		t.Fatalf("read-only options modified project hook directory: %v", err)
	}
}

func TestDirectSpawnWithoutObservableDefaultModelFailsBeforeNativeEffect(t *testing.T) {
	for _, harness := range []string{"codex", "opencode"} {
		t.Run(harness, func(t *testing.T) {
			var manager *NativeManager
			var state *store.Store
			var launched func() int
			if harness == "codex" {
				var runtime *fakeRuntime
				manager, state, runtime = nativeManagerFixture(t)
				launched = func() int { return runtime.launched }
			} else {
				var runtime *fakeOpenCodeRuntime
				manager, state, runtime = openCodeManagerFixture(t)
				launched = func() int { return len(runtime.controllers) }
			}
			manager.config.Workspace = t.TempDir()
			outcome := manager.Spawn(context.Background(), SpawnRequest{
				CommandID: testCommand, InputDigest: testDigest("unobserved-default-" + harness),
				Input: operations.SpawnInput{HarnessID: harness},
			})
			if outcome.Terminal != "failed" || outcome.Code != "setup_required" || launched() != 0 {
				t.Fatalf("spawn=%+v native launches=%d", outcome, launched())
			}
			if _, found, err := state.Journal(context.Background(), testCommand); err != nil || found {
				t.Fatalf("unexpected spawn journal: found=%v err=%v", found, err)
			}
		})
	}
}

func TestSpawnOptionsOpenCodeDoesNotInventDefaultModel(t *testing.T) {
	manager, _, runtime := openCodeManagerFixture(t)
	workspace := t.TempDir()
	manager.config.Workspace = workspace
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte("#!/bin/sh\nprintf '2.0.10\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	coreDirectory := filepath.Join(workspace, ".teamup", "bin")
	if err := os.MkdirAll(coreDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coreDirectory, "teamup-core"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	outcome := manager.SpawnOptions(context.Background(), SpawnOptionsRequest{Input: operations.SpawnOptionsInput{HarnessID: "opencode"}})
	result, ok := outcome.Result.(spawnOptionsResult)
	if outcome.Terminal != "succeeded" || !ok || len(result.Harnesses) != 1 ||
		result.Harnesses[0].AvailabilityCode != "ready" || result.Harnesses[0].ModelSelection != "catalog" ||
		result.Harnesses[0].DefaultModel != nil || result.Harnesses[0].DefaultReasoningEffort != nil ||
		result.Harnesses[0].Reason == nil || len(result.Harnesses[0].Models) == 0 {
		t.Fatalf("options=%+v", outcome)
	}
	if len(runtime.controllers) != 1 || runtime.controllers[0].created != 0 {
		t.Fatalf("options created a native conversation: controllers=%+v", runtime.controllers)
	}
	if _, err := os.Lstat(filepath.Join(workspace, ".opencode")); !os.IsNotExist(err) {
		t.Fatalf("read-only options modified project plugin directory: %v", err)
	}
}

func TestSpawnOptionsDoesNotGateOnNativeVersion(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	manager.config.Workspace = t.TempDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nprintf 'codex-cli 0.999.0\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	outcome := manager.SpawnOptions(context.Background(), SpawnOptionsRequest{Input: operations.SpawnOptionsInput{HarnessID: "codex"}})
	result, ok := outcome.Result.(spawnOptionsResult)
	if !ok || len(result.Harnesses) != 1 || result.Harnesses[0].AvailabilityCode != "ready" || runtime.launched != 1 {
		t.Fatalf("native version gated options=%+v launches=%d", outcome, runtime.launched)
	}
}

func TestDirectCodexSpawnUsesExplicitModelAndCatalogDefaultEffort(t *testing.T) {
	manager, _, runtime := nativeManagerFixture(t)
	manager.config.Workspace = t.TempDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nprintf 'codex-cli 0.154.0\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	model := "luna"
	outcome := manager.Spawn(context.Background(), SpawnRequest{
		CommandID: testCommand, InputDigest: testDigest("direct-codex"),
		Input: operations.SpawnInput{HarnessID: "codex", Model: &model},
	})
	if outcome.Terminal != "succeeded" {
		t.Fatalf("direct spawn=%+v", outcome)
	}
	projection := outcome.Result.(store.PublicBinding)
	if projection.ProfileID != directProfileID || projection.RequestedSettings.Model == nil || *projection.RequestedSettings.Model != "luna" ||
		projection.RequestedSettings.ReasoningEffort == nil || *projection.RequestedSettings.ReasoningEffort != "low" || runtime.launched != 1 {
		t.Fatalf("direct binding=%+v", projection)
	}
	released := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_codex_direct_release", InputDigest: testDigest("codex-direct-release"), Operation: "controller.release",
		Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: projection.Revision},
	}))
	acquired := successfulProjection(t, manager.Mutate(context.Background(), MutationRequest{
		CommandID: "cmd_codex_direct_acquire", InputDigest: testDigest("codex-direct-acquire"), Operation: "controller.acquire",
		Input: operations.MutationInput{BindingID: projection.BindingID, ExpectedRevision: released.Revision},
	}))
	if acquired.BindingID != projection.BindingID || acquired.ProfileID != directProfileID || runtime.launched != 2 {
		t.Fatalf("direct Codex binding was not reacquired exactly: %+v", acquired)
	}
}
