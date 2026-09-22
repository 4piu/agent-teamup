package opencode

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootstrapInstallUpdateIdempotentAndUninstall(t *testing.T) {
	root := t.TempDir()
	sibling := filepath.Join(root, ".opencode", "plugins", "keep.js")
	if err := os.MkdirAll(filepath.Dir(sibling), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("// keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, filepath.FromSlash(pluginRelativePath))
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range [][]byte{[]byte(`const teamupExecutable = "/opt/teamup/bin/teamup";`), []byte(`ctx.tool.transform`), []byte(`context.sessionID`), []byte(`connector", "opencode", "tool`)} {
		if !bytes.Contains(installed, expected) {
			t.Fatalf("plugin missing %s", expected)
		}
	}
	if bytes.Contains(installed, []byte("@opencode/plugin")) {
		t.Fatal("plugin unexpectedly requires @opencode/plugin")
	}
	if InspectBootstrap(root) != InstallInstalled {
		t.Fatalf("state = %s", InspectBootstrap(root))
	}
	repeat, err := PlanBootstrap(root, "/opt/teamup/bin/teamup")
	if err != nil || !bytes.Equal(repeat.Changes[0].Before, repeat.Changes[0].After) {
		t.Fatalf("repeat plan = %#v, %v", repeat, err)
	}
	updated, err := PlanBootstrap(root, "/new/teamup")
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, updated); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if bytes.Contains(data, []byte("/opt/teamup")) || !bytes.Contains(data, []byte("/new/teamup")) {
		t.Fatalf("updated plugin = %s", data)
	}
	uninstall, err := PlanUnbootstrap(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyBootstrap(root, uninstall); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("plugin remains: %v", err)
	}
	if kept, err := os.ReadFile(sibling); err != nil || string(kept) != "// keep\n" {
		t.Fatalf("sibling = %q, %v", kept, err)
	}
}

func TestBootstrapRejectsForeignUnsafeAndStaleFiles(t *testing.T) {
	t.Run("foreign", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, filepath.FromSlash(pluginRelativePath))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("export default {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup"); err == nil || !strings.Contains(err.Error(), "non-Teamup") {
			t.Fatalf("foreign plugin accepted: %v", err)
		}
		if InspectBootstrap(root) != InstallInvalid {
			t.Fatalf("state = %s", InspectBootstrap(root))
		}
	})
	t.Run("symlink parent", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink(t.TempDir(), filepath.Join(root, ".opencode")); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup"); err == nil {
			t.Fatal("unsafe parent accepted")
		}
	})
	t.Run("stale", func(t *testing.T) {
		root := t.TempDir()
		plan, err := PlanBootstrap(root, "/teamup")
		if err != nil {
			t.Fatal(err)
		}
		path := plan.Changes[0].Path
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("raced\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := ApplyBootstrap(root, plan); err == nil || !strings.Contains(err.Error(), "changed after") {
			t.Fatalf("stale plan accepted: %v", err)
		}
	})
}

func TestOwnedPluginRejectsModification(t *testing.T) {
	generated, err := renderPlugin(`/path/with "quote"/teamup`)
	if err != nil {
		t.Fatal(err)
	}
	executable, owned := ownedPluginExecutable(generated)
	if !owned || executable != `/path/with "quote"/teamup` {
		t.Fatalf("owned=%t executable=%q", owned, executable)
	}
	modified := append(append([]byte(nil), generated...), []byte("// changed\n")...)
	if _, owned := ownedPluginExecutable(modified); owned {
		t.Fatal("modified plugin retained ownership")
	}
}
