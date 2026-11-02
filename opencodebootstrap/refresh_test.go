package opencodebootstrap

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// CR-1 (P8 R-23a) for OpenCode: the owner's plugin from the live project was
// written by the older release. It names the project core as
// ./.teamup/bin/teamup-core and carries no room pin. The fixture is the
// release's own plugin with that one line changed and a fresh digest, because
// the older body holds identifiers archtest forbids in the tree.
func crOlderPlugin(t *testing.T) []byte {
	t.Helper()
	body, err := renderPluginBody(managedCoreExecutable, "")
	if err != nil {
		t.Fatal(err)
	}
	current := `const teamupExecutable = "` + managedCoreExecutable + `";`
	if !bytes.Contains(body, []byte(current)) {
		t.Fatal("plugin body has no executable line")
	}
	body = bytes.Replace(body, []byte(current), []byte(`const teamupExecutable = "./.teamup/bin/teamup-core";`), 1)
	digest := sha256.Sum256(body)
	return append(append([]byte(envelopePrefix+fmt.Sprintf("%x", digest)), envelopeSuffix...), body...)
}

func crProject(t *testing.T) (root, path string) {
	t.Helper()
	root = t.TempDir()
	path = filepath.Join(root, ".opencode", "plugins", "teamup.js")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, crOlderPlugin(t), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func TestCR1OlderReleasePluginIsRefreshedInPlace(t *testing.T) {
	root, path := crProject(t)
	other := filepath.Join(root, ".opencode", "plugins", "mine.js")
	if err := os.WriteFile(other, []byte("export default {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, ok, err := PlanRefresh(root)
	if err != nil || !ok || len(plan.Changes) != 1 || plan.Changes[0].Path != path {
		t.Fatalf("refresh = %+v ok=%v err=%v", plan, ok, err)
	}
	want, err := renderPlugin(managedCoreExecutable, "")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plan.Changes[0].After, want) || bytes.Equal(plan.Changes[0].Before, want) {
		t.Fatal("older plugin not rewritten to the release's exact entry")
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	// A second run changes nothing, and the user's own plugin is untouched.
	again, ok, err := PlanRefresh(root)
	if err != nil || !ok || !bytes.Equal(again.Changes[0].Before, again.Changes[0].After) {
		t.Fatalf("second refresh would change the plugin: ok=%v err=%v", ok, err)
	}
	if kept, _ := os.ReadFile(other); string(kept) != "export default {}\n" {
		t.Fatalf("unrelated plugin changed: %q", kept)
	}
}

func TestCR1OlderReleasePluginInstallAndUninstall(t *testing.T) {
	root, path := crProject(t)
	plan, err := PlanBootstrap(root, "/new/release/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatalf("older plugin refused by install: %v", err)
	}
	want, _ := renderPlugin("/new/release/bin/teamup", "prj_00000000000000000000000000")
	if !bytes.Equal(plan.Changes[0].After, want) {
		t.Fatal("install did not write the release's exact entry")
	}
	if InspectBootstrap(root) != InstallInstalled {
		t.Fatalf("state = %s", InspectBootstrap(root))
	}
	removal, err := PlanUnbootstrap(root)
	if err != nil || !removal.Changes[0].Remove || removal.Changes[0].Path != path {
		t.Fatalf("uninstall = %+v err=%v", removal, err)
	}
}

func TestCR1ForeignPluginIsStillRefused(t *testing.T) {
	root, path := crProject(t)
	if err := os.WriteFile(path, []byte("export default {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := PlanRefresh(root); err != nil || ok {
		t.Fatalf("refresh planned a foreign file: ok=%v err=%v", ok, err)
	}
	if _, err := PlanBootstrap(root, "/new/release/bin/teamup", "prj_00000000000000000000000000"); err == nil {
		t.Fatal("foreign plugin replaced")
	}
}
