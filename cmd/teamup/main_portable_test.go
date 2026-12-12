package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestVersionReportsManagerWhenToolchainHasProjectChannel(t *testing.T) {
	useTestConfig(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	root := t.TempDir()
	selected, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(selected.Root)
	core := corePath(selected.Root)
	if err := os.MkdirAll(filepath.Dir(core), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(core, []byte("unused core"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(toolchain.Path(selected.Root), []byte(`{"channel":"stable"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr := captureUpdateOutput(t)
	if code := runCommand([]string{"version", "--json"}); code != 0 {
		t.Fatalf("version --json exited %d: %s", code, readUpdateOutput(t, stderr))
	}
	output := readUpdateOutput(t, stdout)
	var version struct {
		Manager struct {
			Name string `json:"name"`
		} `json:"manager"`
		Core       json.RawMessage `json:"core"`
		CoreStatus string          `json:"core_status"`
	}
	if err := json.Unmarshal([]byte(output), &version); err != nil {
		t.Fatalf("decode version output %q: %v", output, err)
	}
	if version.Manager.Name != "teamup" || version.CoreStatus != "invalid" || version.Core != nil {
		t.Fatalf("expected launcher identity and invalid core status: %s", output)
	}
}

func TestCheckEntryProtocolUsesBuildMinimum(t *testing.T) {
	original := management.MinEntryProtocol
	t.Cleanup(func() { management.MinEntryProtocol = original })
	info := management.Info{EntryProtocol: 1, MinEntryProtocol: 1}

	management.MinEntryProtocol = "1"
	if err := checkEntryProtocol(info, "/source"); err != nil {
		t.Fatalf("shipping minimum rejected protocol-1 core: %v", err)
	}

	management.MinEntryProtocol = "2"
	err := checkEntryProtocol(info, "/source")
	if err == nil || !strings.Contains(err.Error(), "older than this teamup command supports") {
		t.Fatalf("override minimum error = %v; want older-core refusal", err)
	}
}

func TestSelfUpdateDoesNotReadCoreEntryMinimum(t *testing.T) {
	original := management.MinEntryProtocol
	t.Cleanup(func() { management.MinEntryProtocol = original })
	management.MinEntryProtocol = "invalid"

	err := run([]string{"self-update"})
	if err == nil || strings.Contains(err.Error(), "MinEntryProtocol") {
		t.Fatalf("self-update error = %v; want entry-local usage handling", err)
	}
}

func TestManagerDestroysInitOnlyProjectWithoutCore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping manager build")
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	manager := filepath.Join(t.TempDir(), programName("teamup"))
	build := exec.Command("go", "build", "-o", manager, "./cmd/teamup")
	build.Dir = repo
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build manager: %v\n%s", err, output)
	}
	run := func(args ...string) (string, error) {
		command := exec.Command(manager, args...)
		command.Dir = root
		output, err := command.CombinedOutput()
		return string(output), err
	}
	if output, err := run("init"); err != nil {
		t.Fatalf("init-only project: %v\n%s", err, output)
	}
	if output, err := run("install", filepath.Join(root, "missing-source")); err == nil {
		t.Fatalf("missing install source accepted: %s", output)
	}
	crashedStage := filepath.Join(root, ".teamup", ".package-Abc123")
	if err := os.Mkdir(crashedStage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crashedStage, programName("teamup-core")), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	nativeChat := filepath.Join(root, ".native-harness-chat")
	if err := os.WriteFile(nativeChat, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := run("delete", "--dry-run"); err != nil || !strings.Contains(output, "Remove Teamup state") || !strings.Contains(output, ".package-Abc123") {
		t.Fatalf("init-only preview: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(root, ".teamup", "project.json")); err != nil {
		t.Fatalf("dry run changed project: %v", err)
	}
	if output, err := run("delete", "--yes"); err != nil || !strings.Contains(output, "destroyed") {
		t.Fatalf("init-only destroy: %v\n%s", err, output)
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup")); !os.IsNotExist(err) {
		t.Fatalf("init-only state remains: %v", err)
	}
	if contents, err := os.ReadFile(nativeChat); err != nil || string(contents) != "preserve" {
		t.Fatalf("native chat changed: %q, %v", contents, err)
	}
}
