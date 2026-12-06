package copilot

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectortest"
)

// CR-1 (P8 R-23a) for Copilot: the extension the older release wrote (c7d27ec9,
// rendered by that release's own writer; no owner project carries one).
const crRoom = "prj_944npx4t8rjawqzgn8pa0gers4"

func crProject(t *testing.T) (root, path string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "extension-older-release.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	root = t.TempDir()
	path = filepath.Join(root, filepath.FromSlash(extensionRelativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func TestCR1OlderReleaseExtensionIsRefreshedInPlace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the captured older Linux release contains a Unix executable path and checksum")
	}
	root, path := crProject(t)
	other := filepath.Join(filepath.Dir(path), "..", "mine", "extension.mjs")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("export {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, connectortest.NativeFixturePath("/new/release/bin/teamup"), crRoom)
	if err != nil {
		t.Fatalf("older extension refused: %v", err)
	}
	want, err := renderExtension(connectortest.NativeFixturePath("/new/release/bin/teamup"), crRoom)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Changes) != 1 || plan.Changes[0].Path != path || !bytes.Equal(plan.Changes[0].After, want) || bytes.Equal(plan.Changes[0].Before, want) {
		t.Fatal("older extension not rewritten to the release's exact entry")
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	again, err := PlanBootstrap(root, connectortest.NativeFixturePath("/new/release/bin/teamup"), crRoom)
	if err != nil || !bytes.Equal(again.Changes[0].Before, again.Changes[0].After) {
		t.Fatalf("second install would change the extension: %v", err)
	}
	if kept, _ := os.ReadFile(other); string(kept) != "export {}\n" {
		t.Fatalf("unrelated extension changed: %q", kept)
	}
	removal, err := PlanUnbootstrap(root)
	if err != nil || !removal.Changes[0].Remove {
		t.Fatalf("uninstall = %+v err=%v", removal, err)
	}
}

func TestCR1ForeignExtensionIsStillRefused(t *testing.T) {
	root, path := crProject(t)
	if err := os.WriteFile(path, []byte("export {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PlanBootstrap(root, connectortest.NativeFixturePath("/new/release/bin/teamup"), crRoom); err == nil {
		t.Fatal("foreign extension replaced")
	}
	if _, err := PlanUnbootstrap(root); err == nil {
		t.Fatal("foreign extension removed")
	}
}
