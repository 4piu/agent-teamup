package destroy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestDestroyAcceptsOnlyExactReceiptOwnedPluginStage(t *testing.T) {
	for _, changed := range []bool{false, true} {
		name := "exact"
		if changed {
			name = "changed"
		}
		t.Run(name, func(t *testing.T) {
			root := testRoot(t)
			document := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
				Core: toolchain.Core{Source: "local", Version: "test", Commit: "test", BuildTime: "test",
					ExecutableSHA256: strings.Repeat("a", 64)}}
			if err := toolchain.Create(root, document); err != nil {
				t.Fatal(err)
			}
			bundle := testManagedBundle(t, "1.0.0")
			defaultFile := filepath.Join(bundle, "config-defaults", "nested", "settings.json")
			writeTestFile(t, defaultFile, "packaged")
			installed, err := plugininstall.InstallLocal(context.Background(), root, bundle)
			if err != nil {
				t.Fatal(err)
			}
			candidate := filepath.Join(root, ".teamup", "plugin-config", "fixture.service", "defaults", "1.0.0-"+installed.Digest)
			if err := os.RemoveAll(candidate); err != nil {
				t.Fatal(err)
			}
			stage := filepath.Join(filepath.Dir(candidate), ".candidate-"+installed.Digest)
			stageFile := filepath.Join(stage, "nested", "settings.json")
			contents := "packaged"
			if changed {
				contents = "changed"
			}
			writeTestFile(t, stageFile, contents)
			if err := os.Chmod(stageFile, 0o400); err != nil {
				t.Fatal(err)
			}

			plan, err := Preview(context.Background(), root)
			if changed {
				if err == nil || !strings.Contains(err.Error(), "stage differs from ledger") {
					t.Fatalf("changed stage accepted: %v", err)
				}
				if _, err := os.Stat(stageFile); err != nil {
					t.Fatalf("changed stage removed during inspection: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("exact interrupted stage rejected: %v", err)
			}
			if err := Execute(context.Background(), plan); err != nil {
				t.Fatalf("destroy exact interrupted stage: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(root, ".teamup")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("state remains after destroy: %v", err)
			}
		})
	}
}
