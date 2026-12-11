package destroy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/amp"
	"github.com/4piu/agent-teamup/internal/connectors/antigravity"
	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
	opencode "github.com/4piu/agent-teamup/opencodebootstrap"
)

func testRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".teamup", "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeTestFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPreviewAndExecutePreserveForeignHarnessConfiguration(t *testing.T) {
	root := testRoot(t)
	launcher := filepath.Join(root, toolchain.ProgramName("teamup"))
	codexProgram := filepath.Join(root, toolchain.ProgramName("codex"))
	roomID := "prj_00000000000000000000000000"
	agy, err := antigravity.PlanInstall(root, t.TempDir(), launcher, roomID)
	if err != nil {
		t.Fatal(err)
	}
	if err := antigravity.ApplySetup(agy); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(root, ".claude", "notes.txt")
	writeTestFile(t, foreign, "keep native conversation information")
	foreignMCP := filepath.Join(root, ".mcp.json")
	writeTestFile(t, foreignMCP, `{"mcpServers":{"foreign":{"command":"/bin/true"}}}`)
	writeTestFile(t, filepath.Join(root, ".teamup", "data", "room.sqlite3"), "room data")
	if p, err := amp.PlanBootstrap(root, launcher, roomID); err != nil || amp.ApplyBootstrap(root, p) != nil {
		t.Fatalf("amp install: %v", err)
	}
	if p, err := claude.PlanBootstrap(root, launcher, roomID); err != nil || claude.ApplyBootstrap(p) != nil {
		t.Fatalf("claude install: %v", err)
	}
	if p, err := codex.PlanBootstrap(root, launcher, codexProgram, roomID); err != nil || codex.ApplyBootstrap(p) != nil {
		t.Fatalf("codex install: %v", err)
	}
	if p, err := copilot.PlanBootstrap(root, launcher, roomID); err != nil || copilot.ApplyBootstrap(root, p) != nil {
		t.Fatalf("copilot install: %v", err)
	}
	if p, err := opencode.PlanBootstrap(root, launcher, roomID); err != nil || opencode.ApplyBootstrap(root, p) != nil {
		t.Fatalf("opencode install: %v", err)
	}
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Targets) == 0 || plan.Targets[len(plan.Targets)-1].Path != filepath.Join(root, ".teamup") {
		t.Fatalf("state directory is not final target: %+v", plan.Targets)
	}
	if _, err := os.Stat(filepath.Join(root, ".teamup", "project.json")); err != nil {
		t.Fatalf("preview changed project: %v", err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state remains: %v", err)
	}
	if contents, err := os.ReadFile(foreign); err != nil || string(contents) != "keep native conversation information" {
		t.Fatalf("foreign harness file changed: %q, %v", contents, err)
	}
	if contents, err := os.ReadFile(foreignMCP); err != nil || !strings.Contains(string(contents), `"foreign"`) || strings.Contains(string(contents), `"teamup"`) {
		t.Fatalf("foreign MCP configuration changed incorrectly: %q, %v", contents, err)
	}
	for _, rel := range []string{".claude/settings.json", ".codex/config.toml", ".codex/hooks.json", ".agents/hooks.json", ".agents/mcp_config.json"} {
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err == nil && strings.Contains(string(data), "teamup") || err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("owned connector entries remain in %s: %q, %v", rel, data, err)
		}
	}
	for _, rel := range []string{".amp/plugins/teamup.ts", ".github/extensions/teamup/extension.mjs", ".opencode/plugins/teamup.js"} {
		if _, err := os.Lstat(filepath.Join(root, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("owned connector %s remains: %v", rel, err)
		}
	}
}

func TestPreviewAndExecuteInitOnlyProject(t *testing.T) {
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("init-only state remains: %v", err)
	}
}

func TestDestroyRemovesOwnedServerLogsButKeepsOtherLogFiles(t *testing.T) {
	root := testRoot(t)
	logPath := filepath.Join(root, ".teamup", "logs", "server.log")
	writeTestFile(t, logPath, "current")
	writeTestFile(t, filepath.Join(root, ".teamup", "logs", "server.previous.log"), "previous")
	foreign := filepath.Join(root, ".teamup", "logs", "personal.txt")
	writeTestFile(t, foreign, "keep")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatalf("unknown log blocked destroy: %v", err)
	}
	if len(plan.Retained) != 1 || plan.Retained[0] != foreign {
		t.Fatalf("retained = %v", plan.Retained)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if contents, err := os.ReadFile(foreign); err != nil || string(contents) != "keep" {
		t.Fatalf("unknown log was not kept: %q, %v", contents, err)
	}
	if _, err := os.Lstat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned startup diagnostic remains: %v", err)
	}
}

func TestDestroyRemovesDeliveryTraces(t *testing.T) {
	const member = "mem_jj8rkngs0902ancwrmcvg0v3vw"
	for _, tc := range []struct {
		name    string
		foreign string
	}{
		{name: "only delivery traces"},
		{name: "foreign trace", foreign: "mem_notes.trace"},
		{name: "invalid rotation", foreign: member + ".trace.0"},
		{name: "rotation with plus sign", foreign: member + ".trace.+1"},
		{name: "rotation with leading zero", foreign: member + ".trace.01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := testRoot(t)
			state := filepath.Join(root, ".teamup")
			logs := filepath.Join(state, "logs", "connectors")
			owned := []string{member + ".trace", member + ".trace.1", member + ".trace.2"}
			for _, name := range owned {
				writeTestFile(t, filepath.Join(logs, name), "delivery trace")
			}

			var wantRetained []string
			if tc.foreign != "" {
				foreign := filepath.Join(logs, tc.foreign)
				writeTestFile(t, foreign, "personal notes")
				wantRetained = []string{foreign}
			}

			plan, err := Preview(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(plan.Retained, wantRetained) {
				t.Fatalf("retained = %v, want %v", plan.Retained, wantRetained)
			}
			if err := Execute(t.Context(), plan); err != nil {
				t.Fatal(err)
			}
			for _, name := range owned {
				if _, err := os.Lstat(filepath.Join(logs, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("delivery trace %s remains: %v", name, err)
				}
			}
			if tc.foreign == "" {
				if _, err := os.Lstat(state); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("state remains after deleting delivery traces: %v", err)
				}
			} else if data, err := os.ReadFile(filepath.Join(logs, tc.foreign)); err != nil || string(data) != "personal notes" {
				t.Fatalf("foreign trace = %q, %v", data, err)
			}
		})
	}
}
func TestDestroyRemovesPluginDeliveryTraces(t *testing.T) {
	for _, keepForeign := range []bool{false, true} {
		name := "only generated traces"
		if keepForeign {
			name = "with foreign files"
		}
		t.Run(name, func(t *testing.T) {
			root := testRoot(t)
			state := filepath.Join(root, ".teamup")
			logs := filepath.Join(state, "logs", "plugins")
			owned := []string{
				filepath.Join(logs, "teamup.session-manager.trace"),
				filepath.Join(logs, "teamup.session-manager.trace.1"),
			}
			for _, path := range owned {
				writeTestFile(t, path, "delivery trace")
			}
			var retained []string
			if keepForeign {
				retained = []string{
					filepath.Join(logs, "personal notes.trace"),
					filepath.Join(logs, "teamup.session-manager.trace.0"),
				}
				for _, path := range retained {
					writeTestFile(t, path, "keep")
				}
			}
			plan, err := Preview(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(plan.Retained, retained) {
				t.Fatalf("retained = %v, want %v", plan.Retained, retained)
			}
			if err := Execute(t.Context(), plan); err != nil {
				t.Fatal(err)
			}
			for _, path := range owned {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("plugin delivery trace %s remains: %v", path, err)
				}
			}
			if !keepForeign {
				if _, err := os.Lstat(state); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("state remains after deleting plugin delivery traces: %v", err)
				}
			}
			for _, path := range retained {
				if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
					t.Fatalf("foreign file %s = %q, %v", path, data, err)
				}
			}
		})
	}
}

func TestDestroyRemovesServiceLogsButRejectsForeignFilesAndSymlinks(t *testing.T) {
	root := testRoot(t)
	directory := filepath.Join(root, ".teamup", "logs", "plugins")
	for _, name := range []string{"teamup.session-manager.stderr.log", "teamup.session-manager.stderr.log.1"} {
		writeTestFile(t, filepath.Join(directory, name), "diagnostic")
	}
	if _, err := Preview(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(directory, "personal.txt")
	writeTestFile(t, foreign, "keep")
	if plan, err := Preview(context.Background(), root); err != nil || len(plan.Retained) != 1 {
		t.Fatalf("unknown log: retained %v, %v", plan.Retained, err)
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "teamup.fixture.stderr.log")
	if err := os.Symlink(filepath.Join(t.TempDir(), "foreign"), link); err != nil {
		t.Fatal(err)
	}
	if _, err := Preview(context.Background(), root); err == nil {
		t.Fatal("accepted symlinked generated log")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".teamup")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state remains: %v", err)
	}
}

// Unrecognized entries are kept and reported; everything Teamup owns is
// removed, and .teamup survives only to hold them.
func TestUnknownStateIsKeptAndReported(t *testing.T) {
	root := testRoot(t)
	state := filepath.Join(root, ".teamup")
	unknownFile := filepath.Join(state, "personal.txt")
	unknownDir := filepath.Join(state, "backups-2026-10-09")
	writeTestFile(t, unknownFile, "keep")
	writeTestFile(t, filepath.Join(unknownDir, "room.sqlite3"), "backup")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatalf("unknown state blocked the preview: %v", err)
	}
	if len(plan.Retained) != 2 || plan.Retained[0] != unknownDir || plan.Retained[1] != unknownFile {
		t.Fatalf("retained = %v", plan.Retained)
	}
	writeTestFile(t, filepath.Join(state, "later.txt"), "new")
	if err := Execute(context.Background(), plan); err == nil || !strings.Contains(err.Error(), "changed after preview") {
		t.Fatalf("a new unknown entry after preview was accepted: %v", err)
	}
	if err := os.Remove(filepath.Join(state, "later.txt")); err != nil {
		t.Fatal(err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if contents, err := os.ReadFile(unknownFile); err != nil || string(contents) != "keep" {
		t.Fatalf("unknown file: %q, %v", contents, err)
	}
	if contents, err := os.ReadFile(filepath.Join(unknownDir, "room.sqlite3")); err != nil || string(contents) != "backup" {
		t.Fatalf("unknown directory: %q, %v", contents, err)
	}
	if contents, err := os.ReadFile(filepath.Join(state, ".gitignore")); err != nil || string(contents) != "*\n" {
		t.Fatalf("ignore file was not kept: %q, %v", contents, err)
	}
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if strings.Join(names, ",") != ".gitignore,backups-2026-10-09,personal.txt" {
		t.Fatalf("state after destroy = %v", names)
	}
	if _, err := os.Lstat(tombstonePath(root, plan.ProjectID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging directory remains: %v", err)
	}
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatalf("init after destroy with kept entries: %v", err)
	}
}

func TestDestroyWaitsForAcquisitionBeforeRemovingCrashStage(t *testing.T) {
	root := testRoot(t)
	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(root, binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := localruntime.AcquireLifecycleLock(context.Background(), paths.AcquisitionLock)
	if err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(root, ".teamup", ".download-Abc123")
	writeTestFile(t, stage, "partial")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Execute(context.Background(), plan) }()
	select {
	case err := <-done:
		t.Fatalf("destroy did not wait for active acquisition: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := os.Lstat(stage); err != nil {
		t.Fatalf("stage removed before acquisition released: %v", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("destroy did not finish after acquisition release")
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state remains: %v", err)
	}
}

func TestDestroyRejectsAlteredAcquisitionStage(t *testing.T) {
	root := testRoot(t)
	outside := filepath.Join(t.TempDir(), "outside")
	writeTestFile(t, outside, "keep")
	stage := filepath.Join(root, ".teamup", ".package-Abc123")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(stage, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := Preview(context.Background(), root); err == nil || !strings.Contains(err.Error(), "acquisition stage ownership") {
		t.Fatalf("altered stage accepted: %v", err)
	}
	if contents, err := os.ReadFile(outside); err != nil || string(contents) != "keep" {
		t.Fatalf("foreign file changed: %q, %v", contents, err)
	}
}

func TestDestroyLeavesUnknownManualStagePathUntouched(t *testing.T) {
	root := testRoot(t)
	manual := filepath.Join(root, ".teamup", ".download-manual_note")
	writeTestFile(t, manual, "keep")
	if _, err := Preview(context.Background(), root); err == nil || !strings.Contains(err.Error(), "unrecognized acquisition stage name") {
		t.Fatalf("manual stage path accepted without clear error: %v", err)
	}
	if contents, err := os.ReadFile(manual); err != nil || string(contents) != "keep" {
		t.Fatalf("manual stage path changed: %q, %v", contents, err)
	}
}

func TestDestroyRemovesEditedAcquisitionStageButNotAReplacedOne(t *testing.T) {
	root := testRoot(t)
	stage := filepath.Join(root, ".teamup", ".download-Abc123")
	writeTestFile(t, stage, "first")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, stage, "other") // same length, different contents
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatalf("edited stage refused: %v", err)
	}
	if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("edited stage remains: %v", err)
	}

	root = testRoot(t)
	stage = filepath.Join(root, ".teamup", ".download-Abc123")
	writeTestFile(t, stage, "first")
	plan, err = Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Execute(context.Background(), plan); err == nil {
		t.Fatal("a folder in place of the stage file was removed")
	}
}

func TestExecuteRejectsKnownFileReplacedByAnotherTypeBeforeStateMutation(t *testing.T) {
	root := testRoot(t)
	owned := filepath.Join(root, ".teamup", "config.json")
	writeTestFile(t, owned, "one")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(owned); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "elsewhere"), owned); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := Execute(context.Background(), plan); err == nil {
		t.Fatalf("replaced file accepted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".teamup", "project.json")); err != nil {
		t.Fatal(err)
	}
}

func TestDestroyRemovesKnownFileWhateverItsModeOrContents(t *testing.T) {
	root := testRoot(t)
	owned := filepath.Join(root, ".teamup", "config.json")
	writeTestFile(t, owned, "one")
	if err := os.Chmod(owned, 0o664); err != nil {
		t.Skipf("modes unavailable: %v", err)
	}
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatalf("group-writable state file refused: %v", err)
	}
	writeTestFile(t, owned, "two")
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatalf("edited state file refused: %v", err)
	}
	if _, err := os.Lstat(owned); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state file remains: %v", err)
	}
}

func TestRuntimeDescriptorRequiresNormalShutdown(t *testing.T) {
	root := testRoot(t)
	descriptor := filepath.Join(root, ".teamup", "run", "runtime.json")
	writeTestFile(t, descriptor, "descriptor")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.RequiresStop {
		t.Fatal("active runtime descriptor was not reported")
	}
	if err := Execute(context.Background(), plan); err == nil || !strings.Contains(err.Error(), "stop the server") {
		t.Fatalf("runtime descriptor did not block: %v", err)
	}
	if _, err := os.Stat(descriptor); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(descriptor); err != nil {
		t.Fatal(err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatalf("shutdown transition rejected: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".amp", "plugins", "teamup.ts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("uninstalled Amp stub created: %v", err)
	}
}

func TestLiveSocketWithoutDescriptorBlocksDestroy(t *testing.T) {
	root := testRoot(t)
	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := localruntime.Endpoint(binding.ProjectID, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	listener, err := listenTestEndpoint(binding.ProjectID, endpoint)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.RequiresStop {
		t.Fatal("live runtime socket without descriptor was missed")
	}
	if err := Execute(context.Background(), plan); err == nil {
		t.Fatal("live socket was allowed through destroy")
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatalf("closed socket was not accepted: %v", err)
	}
}

func TestGracefulShutdownMayCheckpointSQLite(t *testing.T) {
	root := testRoot(t)
	database := filepath.Join(root, ".teamup", "data", "room.sqlite3")
	wal := database + "-wal"
	writeTestFile(t, database, "before")
	writeTestFile(t, wal, "checkpoint")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, database, "after graceful shutdown")
	if err := os.Remove(wal); err != nil {
		t.Fatal(err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatalf("expected SQLite shutdown transition rejected: %v", err)
	}
}

func TestPluginStagingInventoryAcrossShutdown(t *testing.T) {
	for _, tc := range []struct {
		name       string
		running    bool
		staged     bool
		disappears bool
	}{
		{name: "empty staging removed on stop", running: true, disappears: true},
		{name: "package removed on stop", running: true, staged: true, disappears: true},
		{name: "crash residue is removed by destroy", staged: true},
		{name: "stopped room staging drift is refused", staged: true, disappears: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			root := testRoot(t)
			state := filepath.Join(root, ".teamup")
			stage := filepath.Join(state, "run", "plugin-packages")
			descriptor := filepath.Join(state, "run", "runtime.json")
			if err := os.Mkdir(stage, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.staged {
				writeTestFile(t, filepath.Join(stage, ".upload-test"), "staged package")
			}
			if tc.running {
				writeTestFile(t, descriptor, "descriptor")
			}
			plan, err := Preview(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Retained) != 0 {
				t.Errorf("room-owned staging was retained: %v", plan.Retained)
			}
			if tc.running {
				if err := os.Remove(descriptor); err != nil {
					t.Fatal(err)
				}
			}
			if tc.disappears {
				if err := os.RemoveAll(stage); err != nil {
					t.Fatal(err)
				}
			}
			err = Execute(ctx, plan)
			if !tc.running && tc.disappears {
				if err == nil || !strings.Contains(err.Error(), "changed after preview") {
					t.Fatalf("expected a stopped room to reject drift, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("delete failed: %v", err)
			}
			if _, err := os.Lstat(state); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("delete left project state: %v", err)
			}
		})
	}
}

func TestNewEmptyDirectoryRejectsPreviewDrift(t *testing.T) {
	root := testRoot(t)
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".teamup", "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Execute(context.Background(), plan); err == nil || !strings.Contains(err.Error(), "changed after preview") {
		t.Fatalf("directory drift accepted: %v", err)
	}
}

func TestPartialStateRetainsEnoughBindingToRetry(t *testing.T) {
	root := testRoot(t)
	doc := toolchain.Document{
		FormatVersion: toolchain.FormatVersion,
		Platform:      toolchain.Platform,
		Core: toolchain.Core{
			Source: "local", SourceRef: filepath.Join(root, "fixture"),
			Version:          "test",
			Commit:           "test",
			BuildTime:        "test",
			ExecutableSHA256: strings.Repeat("a", 64),
		},
	}
	if err := toolchain.Create(root, doc); err != nil {
		t.Fatal(err)
	}
	// This is the state after a prior cleanup removed the core but failed
	// before removing the pin. The pin still identifies every remaining
	// managed bundle and must allow a safe retry.
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatalf("partial state could not be inventoried: %v", err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatalf("partial state could not be removed: %v", err)
	}
}

func TestDestroyRecognizesSelectedAndDeselectedManagedBundles(t *testing.T) {
	root := testRoot(t)
	doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "test", Commit: "test", BuildTime: "test",
			ExecutableSHA256: strings.Repeat("a", 64)}}
	if err := toolchain.Create(root, doc); err != nil {
		t.Fatal(err)
	}
	first, err := plugininstall.InstallLocal(context.Background(), root, testManagedBundle(t, "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := plugininstall.InstallLocal(context.Background(), root, testManagedBundle(t, "2.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Update(root, func(doc *toolchain.Document) error {
		delete(doc.Plugins, "fixture.service")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A previous interrupted cleanup may have removed some recorded files.
	// The ledger still proves ownership of every remaining member.
	if err := os.Remove(filepath.Join(filepath.Dir(first.ManifestPath), "LICENSE")); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.Join(filepath.Dir(second.ManifestPath), "user-file")
	writeTestFile(t, unknown, "keep")
	if _, err := Preview(context.Background(), root); err == nil {
		t.Fatal("unrecorded file inside managed bundle was accepted")
	}
	if err := os.Remove(unknown); err != nil {
		t.Fatal(err)
	}
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatalf("old managed bundle rejected: %v", err)
	}
	var firstSeen, secondSeen bool
	for _, target := range plan.Targets {
		if target.Path == first.ManifestPath {
			firstSeen = true
		}
		if target.Path == second.ManifestPath {
			secondSeen = true
		}
	}
	if !firstSeen || !secondSeen {
		t.Fatalf("managed bundles absent from preview: %+v", plan.Targets)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatalf("managed bundles not removed: %v", err)
	}
}

func TestDestroyAcceptsDownloadedPluginArchiveIdentity(t *testing.T) {
	for _, source := range []plugininstall.Source{
		{Kind: "release", Reference: "fixture.service@1.0.0", ArchiveSHA256: strings.Repeat("b", 64)},
		{Kind: "url", ArchiveSHA256: strings.Repeat("c", 64), Reference: "https://example.test/plugin.tar.gz"},
	} {
		t.Run(source.Kind, func(t *testing.T) {
			root := testRoot(t)
			doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
				Core: toolchain.Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "test", Commit: "test", BuildTime: "test",
					ExecutableSHA256: strings.Repeat("a", 64)}}
			if err := toolchain.Create(root, doc); err != nil {
				t.Fatal(err)
			}
			if _, err := plugininstall.InstallBundle(context.Background(), root, testManagedBundle(t, "1.0.0"), source); err != nil {
				t.Fatal(err)
			}
			plan, err := Preview(context.Background(), root)
			if err != nil {
				t.Fatalf("downloaded bundle rejected during destroy preview: %v", err)
			}
			if err := Execute(context.Background(), plan); err != nil {
				t.Fatalf("downloaded bundle could not be destroyed: %v", err)
			}
		})
	}
}

func TestDestroyPreviewsAndRemovesPrivatePluginConfigWithoutShowingContents(t *testing.T) {
	root := testRoot(t)
	doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "test", Commit: "test", BuildTime: "test",
			ExecutableSHA256: strings.Repeat("a", 64)}}
	if err := toolchain.Create(root, doc); err != nil {
		t.Fatal(err)
	}
	bundle := testManagedBundle(t, "1.0.0")
	defaultDir := filepath.Join(bundle, "config-defaults")
	writeTestFile(t, filepath.Join(defaultDir, "settings.json"), `{"greeting":"packaged"}`)
	if _, err := plugininstall.InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, ".teamup", "data", "plugins", "fixture.service", "token")
	writeTestFile(t, secret, "private credential")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, target := range plan.Targets {
		if strings.Contains(target.Path, "private credential") {
			t.Fatal("secret contents appeared in preview")
		}
		if target.Path == secret {
			found = true
		}
	}
	if !found {
		t.Fatal("active plugin config not previewed")
	}
	// The plugin's file in the configuration folder is previewed, and removed
	// with the folder.
	pluginFile := filepath.Join(root, ".teamup", "config", "plugins", "fixture.service.json")
	previewed := false
	for _, target := range plan.Targets {
		previewed = previewed || target.Path == pluginFile
	}
	if !previewed {
		t.Fatalf("plugin file %s not previewed", pluginFile)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup", "config")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration folder remains after destroy: %v", err)
	}
}

func TestDestroyRejectsPluginConfigSymlinkAndUnknownPlugin(t *testing.T) {
	root := testRoot(t)
	doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "test", Commit: "test", BuildTime: "test",
			ExecutableSHA256: strings.Repeat("a", 64)}}
	if err := toolchain.Create(root, doc); err != nil {
		t.Fatal(err)
	}
	if _, err := plugininstall.InstallLocal(context.Background(), root, testManagedBundle(t, "1.0.0")); err != nil {
		t.Fatal(err)
	}
	active := filepath.Join(root, ".teamup", "plugin-config", "fixture.service", "active")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(root, "foreign")
	writeTestFile(t, foreign, "preserve")
	link := filepath.Join(active, "link")
	if err := os.Symlink(foreign, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Preview(context.Background(), root); err == nil {
		t.Fatal("plugin config symlink accepted")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.Join(root, ".teamup", "plugin-config", "unknown.plugin", "active")
	if err := os.MkdirAll(unknown, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Preview(context.Background(), root); err == nil {
		t.Fatal("unknown plugin config tree accepted")
	}
	if data, err := os.ReadFile(foreign); err != nil || string(data) != "preserve" {
		t.Fatalf("foreign target changed: %q, %v", data, err)
	}
}

func testManagedBundle(t *testing.T, version string) string {
	t.Helper()
	bundle := filepath.Join(testRoot(t), ".teamup", "bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	executable := toolchain.ProgramName("fixture-service")
	for name, contents := range map[string]string{
		executable:                "#!/bin/sh\nexit 0\n",
		"LICENSE":                 "fixture license",
		"THIRD_PARTY_NOTICES.txt": "fixture notices",
	} {
		mode := os.FileMode(0o600)
		if name == executable {
			mode = 0o700
		}
		if err := os.WriteFile(filepath.Join(bundle, name), []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	manifest := map[string]any{
		"manifest_version": plugins.ManifestVersion, "plugin_id": "fixture.service", "component_kind": "service",
		"display_name": "Fixture Service", "plugin_version": version,
		"protocol":   map[string]any{"min": plugins.PluginProtocolVersion, "max": plugins.PluginProtocolVersion},
		"entrypoint": map[string]any{"executable": executable, "arguments": []string{}},
		"operations": []any{},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return bundle
}

func TestSymlinkInsideStateIsNeverFollowed(t *testing.T) {
	root := testRoot(t)
	outside := filepath.Join(t.TempDir(), "outside")
	writeTestFile(t, outside, "keep")
	if err := os.Symlink(outside, filepath.Join(root, ".teamup", "config.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Preview(context.Background(), root); err == nil {
		t.Fatal("symlink was accepted")
	}
	if contents, err := os.ReadFile(outside); err != nil || string(contents) != "keep" {
		t.Fatalf("outside target changed: %q, %v", contents, err)
	}
}

func TestUnownedConnectorBlocksWholePlan(t *testing.T) {
	root := testRoot(t)
	path := filepath.Join(root, ".opencode", "plugins", "teamup.js")
	writeTestFile(t, path, "// user plugin")
	if _, err := Preview(context.Background(), root); err == nil {
		t.Fatal("unowned connector accepted")
	}
	if contents, err := os.ReadFile(path); err != nil || string(contents) != "// user plugin" {
		t.Fatalf("foreign connector changed: %q, %v", contents, err)
	}
}

// A recognized name with the wrong type is malformed owned state, never a
// kept unknown entry.
func TestRecognizedNameWithWrongTypeStopsDestroy(t *testing.T) {
	for _, kind := range []string{"directory as file", "directory as symlink", "file as directory"} {
		t.Run(kind, func(t *testing.T) {
			root := testRoot(t)
			state := filepath.Join(root, ".teamup")
			var err error
			switch kind {
			case "directory as file":
				err = os.WriteFile(filepath.Join(state, "logs"), []byte("not a directory"), 0o600)
			case "directory as symlink":
				err = os.Symlink(t.TempDir(), filepath.Join(state, "logs"))
			case "file as directory":
				path := filepath.Join(state, "config.json")
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				err = os.Mkdir(path, 0o700)
			}
			if err != nil {
				t.Fatal(err)
			}
			if plan, err := Preview(context.Background(), root); err == nil || !strings.Contains(err.Error(), "unexpected type for Teamup state") {
				t.Fatalf("wrong-type owned state accepted: retained %v, %v", plan.Retained, err)
			}
		})
	}
}

// The Claude connector's per-session lifecycle and runtime records are
// derived runtime state: destroy removes them and the plugin-owned data beside them.
func TestDestroyRemovesClaudeEventRecords(t *testing.T) {
	root := testRoot(t)
	directory := filepath.Join(root, ".teamup", "data", "plugins", "claude")
	record := filepath.Join(directory, "123e4567-e89b-12d3-a456-426614174000.json")
	lock := filepath.Join(directory, "123e4567-e89b-12d3-a456-426614174000.lock")
	runtime := filepath.Join(directory, "123e4567-e89b-12d3-a456-426614174000.runtime.json")
	runtimeTemporary := filepath.Join(directory, "123e4567-e89b-12d3-a456-426614174000.runtime.12345.tmp")
	writeTestFile(t, record, `{"status":"idle"}`)
	writeTestFile(t, lock, "")
	writeTestFile(t, runtime, `{}`)
	writeTestFile(t, runtimeTemporary, `{}`)
	s3 := filepath.Join(directory, "123e4567-e89b-12d3-a456-426614174000.s3.json")
	s3Temporary := filepath.Join(directory, "123e4567-e89b-12d3-a456-426614174000.s3.json.12345.tmp")
	writeTestFile(t, s3, `{}`)
	writeTestFile(t, s3Temporary, `{}`)
	foreign := filepath.Join(directory, "notes.txt")
	writeTestFile(t, foreign, "keep")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatalf("event records blocked destroy: %v", err)
	}
	if len(plan.Retained) != 0 {
		t.Fatalf("retained = %v", plan.Retained)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{record, lock, runtime, runtimeTemporary, s3, s3Temporary} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("event record %s remains: %v", path, err)
		}
	}
	if _, err := os.Lstat(foreign); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plugin data remains: %v", err)
	}
}

// Destroy plans and removes the two Antigravity workspace entries
// as uninstall does, keeps foreign entries and never touches the user rule.
func TestDestroyRemovesAntigravityWorkspaceEntriesAndKeepsForeignOnes(t *testing.T) {
	root := testRoot(t)
	home := t.TempDir()
	mcp, hooks := filepath.Join(root, ".agents", "mcp_config.json"), filepath.Join(root, ".agents", "hooks.json")
	writeTestFile(t, mcp, `{"mcpServers":{"mine":{"command":"/bin/true"}}}`)
	writeTestFile(t, hooks, `{"mine":{"Stop":[]}}`)
	install, err := antigravity.PlanInstall(root, home, filepath.Join(root, toolchain.ProgramName("teamup")), "prj_00000000000000000000000000")
	if err != nil || antigravity.ApplySetup(install) != nil {
		t.Fatalf("antigravity install: %v", err)
	}
	rule := antigravity.UserSettingsPath(home)
	before, err := os.ReadFile(rule)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	planned := map[string]bool{}
	for _, target := range plan.Targets {
		planned[target.Path] = true
	}
	if !planned[mcp] || !planned[hooks] {
		t.Fatalf("preview misses the Antigravity entries: %+v", plan.Targets)
	}
	if data, _ := os.ReadFile(mcp); !strings.Contains(string(data), `"teamup"`) {
		t.Fatal("preview changed the file")
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	for path, keep := range map[string]string{mcp: `"mine"`, hooks: `"mine"`} {
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), keep) || strings.Contains(string(data), "teamup") {
			t.Fatalf("%s = %q, %v", path, data, err)
		}
	}
	if after, err := os.ReadFile(rule); err != nil || string(after) != string(before) {
		t.Fatalf("the user rule changed: %q, %v", after, err)
	}
}

func TestDestroyRefusesAForeignAntigravityEntry(t *testing.T) {
	root := testRoot(t)
	writeTestFile(t, filepath.Join(root, ".agents", "mcp_config.json"), `{"mcpServers":{"teamup":{"command":"other"}}}`)
	if _, err := Preview(context.Background(), root); err == nil || !strings.Contains(err.Error(), "Antigravity") {
		t.Fatalf("error = %v", err)
	}
}

func TestDestroyRemovesInstalledCoreWithoutComparingItToAPin(t *testing.T) {
	root := testRoot(t)
	core := filepath.Join(root, ".teamup", "programs", "core", toolchain.ProgramName("teamup-core"))
	writeTestFile(t, core, "any program")
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatalf("installed core without a toolchain record refused: %v", err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(core); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("core remains: %v", err)
	}
}

// Every state a recognised state file can be in when delete previews and again
// when it runs.
func TestDestroyEveryKnownFileState(t *testing.T) {
	type step func(t *testing.T, path string)
	remove := func(t *testing.T, path string) {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
	asFolder := func(t *testing.T, path string) {
		remove(t, path)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	asLink := func(t *testing.T, path string) {
		remove(t, path)
		if err := os.Symlink(filepath.Join(filepath.Dir(path), "elsewhere"), path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	edit := func(t *testing.T, path string) { writeTestFile(t, path, "edited by hand") }
	widen := func(t *testing.T, path string) {
		if err := os.Chmod(path, 0o666); err != nil {
			t.Skipf("modes unavailable: %v", err)
		}
	}
	cases := []struct {
		name          string
		beforePreview step
		afterPreview  step
		previewFails  bool
		executeFails  bool
	}{
		{"regular", nil, nil, false, false},
		{"missing", remove, nil, false, false},
		{"wide permissions", widen, nil, false, false},
		{"edited before preview", edit, nil, false, false},
		{"folder", asFolder, nil, true, false},
		{"link", asLink, nil, true, false},
		{"edited after preview", nil, edit, false, false},
		{"widened after preview", nil, widen, false, false},
		{"replaced by a folder after preview", nil, asFolder, false, true},
		{"replaced by a link after preview", nil, asLink, false, true},
		{"removed after preview", nil, remove, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := testRoot(t)
			path := filepath.Join(root, ".teamup", "config.json")
			writeTestFile(t, path, "one")
			if c.beforePreview != nil {
				c.beforePreview(t, path)
			}
			plan, err := Preview(context.Background(), root)
			if c.previewFails {
				if err == nil {
					t.Fatal("preview accepted it")
				}
				return
			}
			if err != nil {
				t.Fatalf("preview refused: %v", err)
			}
			if c.afterPreview != nil {
				c.afterPreview(t, path)
			}
			err = Execute(context.Background(), plan)
			if c.executeFails {
				if err == nil {
					t.Fatal("execute accepted a state that changed type")
				}
				if _, statErr := os.Stat(filepath.Join(root, ".teamup", "project.json")); statErr != nil {
					t.Fatalf("a refused delete removed the binding: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("execute refused: %v", err)
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("state file remains: %v", err)
			}
		})
	}
}
