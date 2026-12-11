package coreinstall

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func buildTransactionCore(t *testing.T, commit string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), toolchain.ProgramName("teamup-core"))
	cmd := exec.Command("go", "build", "-ldflags", "-X github.com/4piu/agent-teamup/internal/buildinfo.Commit="+commit, "-o", path, "github.com/4piu/agent-teamup/cmd/teamup-core")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build core: %v\n%s", err, out)
	}
	return path
}

func TestDeferredActivationRollbackRestoresCoreAndRecord(t *testing.T) {
	oldCore := buildTransactionCore(t, strings.Repeat("a", 40))
	newCore := buildTransactionCore(t, strings.Repeat("b", 40))
	t.Run("installed executable", func(t *testing.T) {
		testDeferredActivationRollback(t, oldCore, newCore, false)
	})
	t.Run("locally replaced executable", func(t *testing.T) {
		testDeferredActivationRollback(t, oldCore, newCore, true)
	})
}

func testDeferredActivationRollback(t *testing.T, oldCore, newCore string, locallyReplaced bool) {
	t.Helper()
	root := t.TempDir()
	if _, err := project.Init(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if err := Install(Options{ProjectRoot: root, BinaryPath: oldCore, SourceKind: "file", SourceRef: oldCore, CallerDir: root, InitialChannel: toolchain.ChannelDev}); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, ".teamup", "programs", "core", toolchain.ProgramName("teamup-core"))
	oldBytes, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if locallyReplaced {
		oldBytes = append(oldBytes, []byte("local change to the same build")...)
		replacement := filepath.Join(filepath.Dir(target), toolchain.ProgramName("locally-edited"))
		if err := os.WriteFile(replacement, oldBytes, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, target); err != nil {
			t.Fatal(err)
		}
	}
	oldRecord, err := os.ReadFile(toolchain.Path(root))
	if err != nil {
		t.Fatal(err)
	}
	pending, err := toolchain.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if pending.Channel != toolchain.ChannelDev {
		t.Fatalf("first pin channel = %q, want %q", pending.Channel, toolchain.ChannelDev)
	}
	if err := Install(Options{ProjectRoot: root, BinaryPath: newCore, SourceKind: "file", SourceRef: newCore, CallerDir: root, DeferredDocument: &pending}); err != nil {
		t.Fatal(err)
	}
	advanced, _ := os.ReadFile(target)
	if bytes.Equal(advanced, oldBytes) {
		t.Fatal("deferred activation did not reach the mutation boundary")
	}
	stillOld, _ := os.ReadFile(toolchain.Path(root))
	if !bytes.Equal(stillOld, oldRecord) {
		t.Fatal("deferred activation wrote the final record")
	}
	if err := RollbackTransaction(root); err != nil {
		t.Fatal(err)
	}
	restored, _ := os.ReadFile(target)
	restoredRecord, _ := os.ReadFile(toolchain.Path(root))
	if !bytes.Equal(restored, oldBytes) || !bytes.Equal(restoredRecord, oldRecord) {
		t.Fatal("rollback did not restore core and record byte-for-byte")
	}
}
