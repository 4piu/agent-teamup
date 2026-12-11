package opencodebootstrap

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testSessionID = "ses_0123456789abcdefghijklmnop"

func TestBootstrapInstallUpdateIdempotentAndUninstall(t *testing.T) {
	root := t.TempDir()
	sibling := filepath.Join(root, ".opencode", "plugins", "keep.js")
	if err := os.MkdirAll(filepath.Dir(sibling), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("// keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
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
	for _, expected := range [][]byte{
		[]byte(`const teamupExecutable = "/opt/teamup/bin/teamup";`),
		[]byte(`ctx.tool.transform`), []byte(`ctx.session.hook("prompt"`), []byte(`ctx.event.subscribe`),
		[]byte(`context.sessionID`), []byte(`["connector", "opencode", "bridge"]`),
		[]byte(`return async () =>`),
	} {
		if !bytes.Contains(installed, expected) {
			t.Fatalf("plugin missing %s", expected)
		}
	}
	// The receipt-era native input machinery is gone: no interrupt, no
	// private delivery reports or legacy input IDs. Inbox delivery
	// events now identify person-started turns for usage recovery.
	for _, retired := range [][]byte{[]byte(`ctx.session.interrupt`), []byte(`"delivery.`), []byte(`teamup_input_id`)} {
		if bytes.Contains(installed, retired) {
			t.Fatalf("plugin still contains %s", retired)
		}
	}
	if bytes.Contains(installed, []byte("@opencode/plugin")) {
		t.Fatal("plugin unexpectedly requires @opencode/plugin")
	}
	if InspectBootstrap(root) != InstallInstalled {
		t.Fatalf("state = %s", InspectBootstrap(root))
	}
	repeat, err := PlanBootstrap(root, "/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil || !bytes.Equal(repeat.Changes[0].Before, repeat.Changes[0].After) {
		t.Fatalf("repeat plan = %#v, %v", repeat, err)
	}
	updated, err := PlanBootstrap(root, "/new/teamup", "prj_00000000000000000000000000")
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
		if _, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000"); err == nil || !strings.Contains(err.Error(), "non-Teamup") {
			t.Fatalf("foreign plugin accepted: %v", err)
		}
		if InspectBootstrap(root) != InstallInvalid {
			t.Fatalf("state = %s", InspectBootstrap(root))
		}
	})
	t.Run("file where a folder belongs", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".opencode"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000"); err == nil || !strings.Contains(err.Error(), "is not a folder") {
			t.Fatalf("file parent accepted: %v", err)
		}
	})
	t.Run("stale", func(t *testing.T) {
		root := t.TempDir()
		plan, err := PlanBootstrap(root, "/teamup", "prj_00000000000000000000000000")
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
	generated, err := renderPlugin(`/path/with "quote"/teamup`, "prj_00000000000000000000000000")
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

func TestGeneratedPluginHasValidJavaScriptSyntax(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	body, err := renderPluginBody("/opt/teamup/bin/teamup", "prj_00000000000000000000000000")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "teamup.mjs")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(node, "--check", path).CombinedOutput(); err != nil {
		t.Fatalf("generated plugin syntax: %v\n%s", err, output)
	}
}

// A managed start refreshes an existing owned plugin to the bundle's source while keeping the copy's own executable and
// room pin, and leaves a current copy untouched (no write).
func TestRefreshPlanRewritesAStaleOwnedPluginKeepingItsPins(t *testing.T) {
	root := t.TempDir()
	const pinned = "prj_00000000000000000000000000"
	const executable = "/opt/teamup/bin/teamup"
	current, err := renderPlugin(executable, pinned)
	if err != nil {
		t.Fatal(err)
	}
	// An older bundle: the same envelope around a different source.
	staleBody, err := renderPluginBody(executable, pinned)
	if err != nil {
		t.Fatal(err)
	}
	staleBody = append(staleBody, []byte("\n// an older bundle\n")...)
	digest := sha256.Sum256(staleBody)
	stale := append(append(append([]byte(envelopePrefix), []byte(fmt.Sprintf("%x", digest))...), envelopeSuffix...), staleBody...)
	path := filepath.Join(root, filepath.FromSlash(pluginRelativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, stale, 0o644); err != nil {
		t.Fatal(err)
	}

	if ok, err := PluginCurrent(root); err != nil || ok {
		t.Fatalf("a stale copy reads as current: %v %v", ok, err)
	}
	plan, ok, err := PlanRefresh(root)
	if err != nil || !ok || !bytes.Equal(plan.Changes[0].After, current) {
		t.Fatalf("a stale copy was not refreshed with its own pins: ok=%v err=%v", ok, err)
	}
	if err := ApplyBootstrap(root, plan); err != nil {
		t.Fatal(err)
	}
	written, _ := os.ReadFile(path)
	if !bytes.Equal(written, current) {
		t.Fatal("the refreshed plugin was not written")
	}
	info1, _ := os.Stat(path)
	again, _, err := PlanRefresh(root)
	if err != nil || !bytes.Equal(again.Changes[0].After, again.Changes[0].Before) {
		t.Fatalf("a current copy would be rewritten: %v", err)
	}
	if err := ApplyBootstrap(root, again); err != nil {
		t.Fatal(err)
	}
	info2, _ := os.Stat(path)
	if !info2.ModTime().Equal(info1.ModTime()) {
		t.Fatal("a current plugin was rewritten")
	}
}

func TestRefreshPlanNeverWritesAnUnbootstrappedProject(t *testing.T) {
	root := t.TempDir()
	if _, ok, err := PlanRefresh(root); err != nil || ok {
		t.Fatalf("a project with no plugin was planned: ok=%v err=%v", ok, err)
	}
	if ok, err := PluginCurrent(root); err != nil || !ok {
		t.Fatalf("an unbootstrapped project is not stale: %v %v", ok, err)
	}
	path := filepath.Join(root, filepath.FromSlash(pluginRelativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("// the owner's own plugin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := PlanRefresh(root); err != nil || ok {
		t.Fatalf("a non-Teamup plugin was planned for rewrite: ok=%v err=%v", ok, err)
	}
}
