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

// An install interrupted while writing the plugin's file leaves only the
// installer's temporary file inside the configuration folder, which destroy
// owns: it is previewed and removed with the folder.
func TestDestroyRemovesAnInterruptedPluginFileWrite(t *testing.T) {
	root := testRoot(t)
	document := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "local", SourceRef: filepath.Join(root, "fixture"), Version: "test", Commit: "test", BuildTime: "test",
			ExecutableSHA256: strings.Repeat("a", 64)}}
	if err := toolchain.Create(root, document); err != nil {
		t.Fatal(err)
	}
	bundle := testManagedBundle(t, "1.0.0")
	writeTestFile(t, filepath.Join(bundle, "config-defaults", "settings.json"), `{"greeting":"packaged"}`)
	if _, err := plugininstall.InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatal(err)
	}
	temporary := filepath.Join(root, ".teamup", "config", "plugins", ".fixture.service.json.installing")
	writeTestFile(t, temporary, `{"greeting":"half`)
	plan, err := Preview(context.Background(), root)
	if err != nil {
		t.Fatalf("interrupted write rejected: %v", err)
	}
	if err := Execute(context.Background(), plan); err != nil {
		t.Fatalf("destroy with an interrupted write: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state remains after destroy: %v", err)
	}
}
