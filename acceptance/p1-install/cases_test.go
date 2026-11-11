//go:build acceptance

package p1install

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// C-1: the first install from a checkout, through `go run`, leaves a plain
// executable at ~/.local/bin/teamup that reports the checkout's commit.
func TestC1FirstInstallFromSource(t *testing.T) {
	s := newSandbox(t)
	checkout := s.checkout("checkout")
	head := gitHead(t, checkout)
	out, errOut, code := s.runExe(checkout, "go", "run", "./cmd/teamup", "self-update", "--from", checkout)
	if code != 0 {
		t.Fatalf("go run ./cmd/teamup self-update --from %s: exit %d\nstdout:\n%s\nstderr:\n%s", checkout, code, out, errOut)
	}
	info, err := os.Lstat(s.teamup())
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o755 {
		t.Fatalf("%s: want a regular file with mode 0755, got %v (err %v)", s.teamup(), info, err)
	}
	version, _, code := s.run(s.root, "version", "--json")
	if code != 0 {
		t.Fatalf("installed entry version --json exited %d: %s", code, version)
	}
	var reported struct {
		Manager struct {
			Commit string `json:"commit"`
			Dirty  *bool  `json:"dirty"`
		} `json:"manager"`
	}
	if err := json.Unmarshal([]byte(version), &reported); err != nil {
		t.Fatalf("version --json is not JSON: %v\n%s", err, version)
	}
	if reported.Manager.Commit != head || reported.Manager.Dirty == nil || *reported.Manager.Dirty {
		t.Fatalf("installed entry reports commit %q dirty %v; want commit %s and dirty=false\n%s", reported.Manager.Commit, reported.Manager.Dirty, head, version)
	}
	if !strings.Contains(out+errOut, pathHint) {
		t.Fatalf("~/.local/bin is not on PATH, yet the hint %q is missing:\n%s%s", pathHint, out, errOut)
	}
}

// C-2: from a project, `teamup install --from <checkout>` then plain teamup.
func TestC2InstallFromFolderThenPlainTeamup(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	checkout := s.checkout("checkout")
	head := gitHead(t, checkout)
	out := s.must(s.project, "install", "--from", checkout)
	short := head[:7]
	if !regexp.MustCompile(`Installed core from .* at ` + short + `\w*\.?`).MatchString(out) {
		t.Fatalf("install output has no \"Installed core from <path> at <short commit>\" line:\n%s", out)
	}
	source := objectAt(t, s.record(), "core", "source")
	if source["kind"] != "dir" || source["path"] != canonical(t, checkout) || source["commit"] != head || source["dirty"] != false {
		t.Fatalf("core source = %v; want kind dir, path %s, commit %s, dirty false", source, canonical(t, checkout), head)
	}
	version := s.must(s.project, "version")
	want := "from " + canonical(t, checkout) + " at "
	if !strings.Contains(version, want) || strings.Contains(version, "uncommitted changes") {
		t.Fatalf("version has no %q line for a clean checkout:\n%s", want, version)
	}
	s.must(s.project, "server", "up", "-d")
	s.must(s.project, "chat", "members")
}

// C-3: reinstalling an edited checkout keeps the commit, marks it dirty and
// changes the core; with the room running the quiescence refusal is unchanged.
func TestC3ReinstallAfterEdit(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	checkout := s.checkout("checkout")
	head := gitHead(t, checkout)
	s.must(s.project, "install", "--from", checkout)
	before := s.coreSHA()
	editCore(t, checkout, "C3")
	s.must(s.project, "server", "up", "-d")
	running := snapshot(t, filepath.Join(s.project, ".teamup", "programs", "core"))
	s.expectRefusal(s.project, "project server is active; stop it before installing", "install", "--from", checkout)
	assertSame(t, "refused install with the room running", running, snapshot(t, filepath.Join(s.project, ".teamup", "programs", "core")))
	s.must(s.project, "server", "down", "--force")
	s.must(s.project, "install", "--from", checkout)
	source := objectAt(t, s.record(), "core", "source")
	if source["commit"] != head || source["dirty"] != true {
		t.Fatalf("after editing a tracked file core source = %v; want commit %s and dirty true", source, head)
	}
	if s.coreSHA() == before {
		t.Fatal("core executable did not change after the edit")
	}
	if version := s.must(s.project, "version"); !strings.Contains(version, "(uncommitted changes)") {
		t.Fatalf("version does not flag the uncommitted build:\n%s", version)
	}
}

// wrapperCore writes an executable that reports the real core's management
// info with the entry-protocol fields replaced, and logs every invocation.
// Everything else is passed to the real core unchanged.
func wrapperCore(t *testing.T, dir, name, minEntry, entry string) (path, log string) {
	t.Helper()
	path, log = filepath.Join(dir, name), filepath.Join(dir, name+".log")
	script := "#!/bin/sh\n" +
		"echo \"$*\" >> '" + log + "'\n" +
		"if [ \"$1\" = __management ] && [ \"$2\" = info ]; then\n" +
		"  '" + coreBin + "' \"$@\" | sed -E 's/\"min_entry_protocol\":[0-9]+/\"min_entry_protocol\":" + minEntry + "/; s/\"entry_protocol\":[0-9]+/\"entry_protocol\":" + entry + "/'\n" +
		"else exec '" + coreBin + "' \"$@\"; fi\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, log
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// C-4: a core that needs a newer entry is refused before it runs; a core at an
// equal protocol is accepted.
func TestC4EntryTooOld(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	s.must(s.project, "install", coreBin)
	// An equal protocol is accepted: reading needs the real scratch server.
	s.must(s.project, "server", "up", "-d")
	s.must(s.project, "chat", "members")
	s.must(s.project, "server", "down", "--force")
	newer, log := wrapperCore(t, s.root, "core-needs-newer-entry", "999999", "999999")
	s.must(s.project, "install", newer)
	before := readLog(t, log)
	all := s.expectRefusal(s.project, entryOldText, "chat", "members")
	if !strings.Contains(all, "teamup self-update --from ") {
		t.Fatalf("refusal lacks the self-update remedy:\n%s", all)
	}
	if added := strings.TrimPrefix(readLog(t, log), before); strings.Contains(added, "chat") {
		t.Fatalf("the core was executed for the refused command; new invocations:\n%s", added)
	}
}

// C-5 (NOPROTECT N-1, N-2, N-3): there is no protection. `teamup protect` is an
// unknown command, --confirm-protected is an unknown argument, and an install
// of a build with uncommitted changes succeeds in any project.
func TestC5NoProtection(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	// An unknown launcher command is answered by the project's core, so one is installed first.
	s.must(s.project, "install", coreBin)
	bogusOut, bogusErr, bogusCode := s.run(s.project, "no-such-command")
	if bogusCode == 0 {
		t.Fatalf("fixture precondition: an unknown command fails; got exit 0\n%s%s", bogusOut, bogusErr)
	}
	// The answers are compared with the command's own name standing for itself (whole word only).
	shape := func(text, name string) string {
		return regexp.MustCompile(`\b`+regexp.QuoteMeta(name)+`\b`).ReplaceAllString(strings.ReplaceAll(text, s.project, "<project>"), "<name>")
	}
	for _, args := range [][]string{{"protect"}, {"protect", "on"}} {
		out, errOut, code := s.run(s.project, args...)
		if code != bogusCode || shape(out+errOut, args[0]) != shape(bogusOut+bogusErr, "no-such-command") {
			t.Errorf("N-1: teamup %v answers like an unknown command (exit %d):\nwant %q\ngot  %q (exit %d)", args, bogusCode, bogusOut+bogusErr, out+errOut, code)
		}
	}
	helpOut, helpErr, _ := s.run(s.project, "help")
	if strings.Contains(helpOut+helpErr, "protect") {
		t.Errorf("N-1: teamup help still mentions protection:\n%s%s", helpOut, helpErr)
	}
	clean := s.checkout("clean")
	dirty := s.checkout("dirty")
	editCore(t, dirty, "C5")
	before := snapshot(t, s.project)
	out := s.expectRefusal(s.project, "usage: teamup install --from <dir> [--core] [--plugin <name>]", "install", "--from", clean, "--confirm-protected")
	if strings.Contains(out, "--confirm-protected]") || strings.Contains(out, "protected") {
		t.Errorf("N-2: the usage line still names the flag:\n%s", out)
	}
	assertSame(t, "refused unknown flag", before, snapshot(t, s.project))
	if out := s.must(s.project, "install", "--from", dirty); !strings.Contains(out, " (uncommitted changes)") {
		t.Errorf("N-3: a dirty build installs and is printed with its marker:\n%s", out)
	}
	if source := objectAt(t, s.record(), "core", "source"); source["dirty"] != true {
		t.Errorf("N-3: the record says dirty: true, got %v", source["dirty"])
	}
	if raw, err := os.ReadFile(filepath.Join(s.project, ".teamup", "project.json")); err != nil || strings.Contains(string(raw), "protected") {
		t.Errorf("the binding holds no protection field: %v\n%s", err, raw)
	}
}

// restrictedPath builds a PATH folder holding only the named tools.
func restrictedPath(t *testing.T, dir string, tools ...string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		real, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("%s is needed for the test: %v", tool, err)
		}
		if err := os.Symlink(real, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// C-6: npm missing for the Web UI plugin is refused before any change.
func TestC6MissingTool(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	checkout := s.checkout("checkout")
	only := restrictedPath(t, filepath.Join(s.root, "tools"), "go", "git", "sh")
	s.env = append(s.env, "PATH="+only)
	before := snapshot(t, s.project)
	s.expectRefusal(s.project, "Building from source needs npm. Install it and try again.", "install", "--from", checkout, "--plugin", "webui")
	assertSame(t, "install without npm", before, snapshot(t, s.project))
}

// C-7: a failed build leaves the project unchanged, names the part, and
// leaves no build folder behind.
func TestC7FailedBuild(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	checkout := s.checkout("checkout")
	breakBuild(t, checkout, "cmd/teamup-core/main.go")
	before := snapshot(t, s.project)
	out, errOut, code := s.run(s.project, "install", "--from", checkout)
	if code == 0 || !strings.Contains(strings.ToLower(out+errOut), "core") {
		t.Fatalf("broken core build: exit %d, want failure naming the core part\n%s%s", code, out, errOut)
	}
	assertSame(t, "failed build", before, snapshot(t, s.project))
	if left := s.buildFolders(); len(left) != 0 {
		t.Fatalf("build folders remain after a failed build: %v", left)
	}
}

// C-8: setup files point at the invoked entry, and the command says so.
func TestC8SetupFilePath(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	s.must(s.project, "install", coreBin)
	out := s.must(s.project, "connector", "claude", "install")
	want := "Setup files point to " + s.teamup() + "."
	if !strings.Contains(out, want) {
		t.Fatalf("connector install output lacks %q:\n%s", want, out)
	}
	found := false
	for _, name := range []string{".mcp.json", filepath.Join(".claude", "settings.json")} {
		if data, err := os.ReadFile(filepath.Join(s.project, name)); err == nil && strings.Contains(string(data), s.teamup()) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no written Claude setup entry contains %s", s.teamup())
	}
}

// C-9: the later sources are refused with the same exact text.
func TestC9UnsupportedSources(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	before := snapshot(t, s.project)
	for _, source := range []string{"git:x@y", "release:1.0"} {
		s.expectRefusal(s.project, unsupportedText, "install", "--from", source)
	}
	assertSame(t, "unsupported sources", before, snapshot(t, s.project))
}

// C-11: an install that fails before or inside the commit changes nothing.
// (a) uses a real build failure in the second plugin. (b) and (c) use the
// contract A2 seam TEAMUP_TEST_FAIL_AT, plus filesystem faults as an extra check.
func TestC11OneInstallTransaction(t *testing.T) {
	prepare := func(t *testing.T) (*sandbox, string) {
		s := newSandbox(t)
		s.installEntry()
		s.initProject()
		checkout := s.checkout("checkout")
		s.must(s.project, "install", "--from", checkout, "--core")
		return s, checkout
	}
	pluginDirs := func(s *sandbox) []string {
		entries, _ := os.ReadDir(filepath.Join(s.project, ".teamup", "programs", "plugins"))
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	t.Run("a second plugin build fails", func(t *testing.T) {
		s, checkout := prepare(t)
		breakBuild(t, checkout, "plugins/discord-bridge/cmd/teamup-discord-bridge/main.go")
		before, plugins := snapshot(t, s.project), pluginDirs(s)
		out, errOut, code := s.run(s.project, "install", "--from", checkout, "--plugin", "session-manager", "--plugin", "discord-bridge")
		if code == 0 {
			t.Fatalf("install with a broken second plugin succeeded:\n%s%s", out, errOut)
		}
		assertSame(t, "(a)", before, snapshot(t, s.project))
		if got := pluginDirs(s); len(got) != len(plugins) {
			t.Fatalf("(a) left published plugin bundles: %v", got)
		}
	})
	for name, dir := range map[string]string{"b staging the core fails after the plugins are published": ".teamup/programs/core", "c the record write fails": ".teamup"} {
		t.Run("filesystem fault: "+name, func(t *testing.T) {
			s, checkout := prepare(t)
			editCore(t, checkout, "C11")
			before, plugins, coreBefore := snapshot(t, s.project), pluginDirs(s), s.coreSHA()
			locked := filepath.Join(s.project, dir)
			if err := os.Chmod(locked, 0o500); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(locked, 0o700)
			out, errOut, code := s.run(s.project, "install", "--from", checkout, "--core", "--plugin", "session-manager")
			_ = os.Chmod(locked, 0o700)
			if code == 0 {
				t.Fatalf("install succeeded with %s unwritable:\n%s%s", dir, out, errOut)
			}
			assertSame(t, name, before, snapshot(t, s.project))
			if s.coreSHA() != coreBefore {
				t.Fatal("core changed")
			}
			if got := pluginDirs(s); len(got) != len(plugins) {
				t.Fatalf("%s left published plugin bundles: %v", name, got)
			}
		})
	}
	// The test-only seam (contract A2) fails the install at the exact stage.
	for _, stage := range []string{"after_plugins_published", "core_activate", "record_write"} {
		t.Run("seam: "+stage, func(t *testing.T) {
			s, checkout := prepare(t)
			editCore(t, checkout, "C11"+stage)
			before, plugins, coreBefore := snapshot(t, s.project), pluginDirs(s), s.coreSHA()
			s.env = append(s.env, "TEAMUP_ENABLE_TEST_COMMANDS=1", "TEAMUP_TEST_FAIL_AT="+stage)
			out, errOut, code := s.run(s.project, "install", "--from", checkout, "--core", "--plugin", "session-manager")
			if code == 0 {
				t.Fatalf("install succeeded with the failure injected at %s:\n%s%s", stage, out, errOut)
			}
			assertSame(t, stage, before, snapshot(t, s.project))
			if s.coreSHA() != coreBefore {
				t.Fatal("core changed")
			}
			if got := pluginDirs(s); len(got) != len(plugins) && stage != "record_write" && stage != "core_activate" {
				t.Fatalf("%s left published plugin bundles: %v", stage, got)
			}
		})
	}
}

// C-11, prior selection: a core and a plugin are already installed; a failed
// attempt with a different core and a different plugin build must restore every
// original byte, mode and selection and remove what it published.
func TestC11PriorSelectedPluginRestored(t *testing.T) {
	pluginTree := func(s *sandbox) map[string]string {
		return snapshot(t, filepath.Join(s.project, ".teamup", "programs", "plugins"))
	}
	for _, stage := range []string{"after_plugins_published", "core_activate", "record_write"} {
		t.Run("seam: "+stage, func(t *testing.T) {
			s := newSandbox(t)
			s.installEntry()
			s.initProject()
			checkout := s.checkout("checkout")
			s.must(s.project, "install", "--from", checkout, "--core", "--plugin", "session-manager")
			// Before: the known prior core + plugin A.
			before, coreBefore, pluginsBefore := snapshot(t, s.project), s.coreSHA(), pluginTree(s)
			listBefore := s.must(s.project, "plugin", "list", "--json")
			recordBefore := sha256File(t, filepath.Join(s.project, ".teamup", "toolchain.json"))
			if len(pluginsBefore) < 2 {
				t.Fatalf("prior plugin A was not published: %v", pluginsBefore)
			}
			// Attempt: a different core and a different plugin build B.
			editCore(t, checkout, "C11prior"+stage)
			appendTo(t, filepath.Join(checkout, "plugins", "session-manager", "cmd", "teamup-session-manager", "main.go"),
				"\nconst p1PluginEdit"+stage+" = \""+stage+"\"\n")
			s.env = append(s.env, "TEAMUP_ENABLE_TEST_COMMANDS=1", "TEAMUP_TEST_FAIL_AT="+stage)
			out, errOut, code := s.run(s.project, "install", "--from", checkout, "--core", "--plugin", "session-manager")
			if code == 0 {
				t.Fatalf("install succeeded with the failure injected at %s:\n%s%s", stage, out, errOut)
			}
			// After: every original byte, mode, record and selection is back.
			assertSame(t, stage+" project", before, snapshot(t, s.project))
			assertSame(t, stage+" plugins", pluginsBefore, pluginTree(s))
			if s.coreSHA() != coreBefore {
				t.Fatal("core changed")
			}
			if got := sha256File(t, filepath.Join(s.project, ".teamup", "toolchain.json")); got != recordBefore {
				t.Fatal("toolchain record changed")
			}
			if got := s.must(s.project, "plugin", "list", "--json"); got != listBefore {
				t.Fatalf("plugin selection changed:\nbefore: %s\nafter:  %s", listBefore, got)
			}
			// The attempted build really differs: the same edits installed without
			// the fault produce a different core and a different plugin bundle.
			clean := &sandbox{t: s.t, root: s.root, home: s.home, project: s.project}
			for _, kv := range s.env {
				if !strings.HasPrefix(kv, "TEAMUP_ENABLE_TEST_COMMANDS=") && !strings.HasPrefix(kv, "TEAMUP_TEST_FAIL_AT=") {
					clean.env = append(clean.env, kv)
				}
			}
			clean.must(s.project, "install", "--from", checkout, "--core", "--plugin", "session-manager")
			if s.coreSHA() == coreBefore {
				t.Fatal("the attempted core bytes do not differ from the prior core")
			}
			if sameKeys(pluginTree(s), pluginsBefore) {
				t.Fatal("the attempted plugin bytes do not differ from the prior plugin")
			}
		})
	}
}

func sameKeys(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

// C-12: a SIGKILLed build leaves a folder; the next install --from removes it.
func TestC12SigkillLeftover(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	checkout := s.checkout("checkout")
	before := snapshot(t, s.project)
	killed := exec.Command(s.teamup(), "install", "--from", checkout)
	killed.Dir, killed.Env = s.project, s.env
	killed.SysProcAttr = &syscallGroup
	if err := killed.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	var first []string
	for time.Now().Before(deadline) {
		if first = s.buildFolders(); len(first) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	killGroup(killed)
	_ = killed.Wait()
	if len(first) == 0 {
		t.Fatal("the build never created a folder under ~/.cache/teamup/build")
	}
	assertSame(t, "killed run", before, snapshot(t, s.project))
	s.must(s.project, "install", "--from", checkout)
	for _, name := range s.buildFolders() {
		for _, old := range first {
			if name == old {
				t.Fatalf("leftover build folder %s survived the next install --from", name)
			}
		}
	}
}

// C-13: a prebuilt core has an unknown origin and a protected project refuses it.
func TestC13PrebuiltOrigin(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	s.must(s.project, "install", coreBin)
	source := objectAt(t, s.record(), "core", "source")
	if source["kind"] != "file" || source["commit"] != nil || source["dirty"] != nil {
		t.Fatalf("prebuilt core source = %v; want kind file with null commit and dirty", source)
	}
	if version := s.must(s.project, "version"); !strings.Contains(version, "(file, origin unknown)") {
		t.Fatalf("version does not say the origin is unknown:\n%s", version)
	}
	// N-3: a prebuilt build installs in every project, its unknown origin only recorded.
	s.must(s.project, "install", coreBin)
}

// minEntryLink is the build-only seam (contract P1 A3): the shipping entry
// keeps minimum 1; a test entry is linked with minimum 2.
const minEntryLink = "github.com/4piu/agent-teamup/internal/management.MinEntryProtocol=2"

// buildMinimumTwoEntry builds a second entry from the checkout under test,
// linked with entry minimum 2. It is not the shipping entry.
func buildMinimumTwoEntry(t *testing.T, dest string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-ldflags", "-X "+minEntryLink, "-o", dest, "./cmd/teamup")
	cmd.Dir, cmd.Env = moduleRoot, append(os.Environ(), goEnv...)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build minimum-2 test entry: %v\n%s", err, data)
	}
}

// C-14: a project and entry that do not match refuse with the exact remedy
// text in both directions, and self-update still works inside the project.
// The older-core direction uses a valid protocol-1 core with a test entry
// linked with minimum 2 (A3); the shipping entry is a different artifact.
func TestC14ProtocolMinimumsBothWays(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	checkout := s.checkout("checkout")
	newer, _ := wrapperCore(t, s.root, "core-needs-newer-entry", "999999", "999999")
	s.must(s.project, "install", newer)
	s.expectRefusal(s.project, entryOldText, "chat", "members")

	// Swap in the minimum-2 test entry; the core stays a valid protocol-1 core.
	testEntry := filepath.Join(s.root, "teamup-min2")
	buildMinimumTwoEntry(t, testEntry)
	shippingDigest, testDigest := sha256File(t, s.teamup()), sha256File(t, testEntry)
	if shippingDigest == testDigest || shippingDigest != sha256File(t, entryBin) {
		t.Fatalf("entry digests: shipping %s test %s shared %s; the test entry must differ", shippingDigest, testDigest, sha256File(t, entryBin))
	}
	data, err := os.ReadFile(testEntry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.teamup(), data, 0o755); err != nil {
		t.Fatal(err)
	}
	older, log := wrapperCore(t, s.root, "core-protocol-1", "1", "1")
	s.must(s.project, "install", older)
	before := readLog(t, log)
	all := s.expectRefusal(s.project, coreOldText, "chat", "members")
	if !strings.Contains(all, "teamup install --from ") {
		t.Fatalf("refusal lacks the install remedy:\n%s", all)
	}
	// Verifying and probing the selected core is inherent to the protocol
	// check; the refused command itself must never reach the core.
	added := strings.Split(strings.TrimSpace(strings.TrimPrefix(readLog(t, log), before)), "\n")
	for _, call := range added {
		if call != "version --json" && call != "__management info" {
			t.Fatalf("the core was invoked beyond metadata checks for the refused command; new invocations:\n%s", strings.Join(added, "\n"))
		}
	}
	// Recovery is entry-local: self-update replaces the test entry.
	s.must(s.project, "self-update", "--from", checkout)
	if got := sha256File(t, s.teamup()); got == testDigest {
		t.Fatal("self-update left the minimum-2 test entry in place")
	}
	// The project still selects the protocol wrapper; a real server needs a real core.
	s.must(s.project, "install", coreBin)
	s.must(s.project, "server", "up", "-d")
	s.must(s.project, "chat", "members")
}

// C-14b: a core reporting entry protocol 0 is invalid metadata and is refused
// at install, before any selection changes; this is not the older-core refusal.
func TestC14bInvalidProtocolZeroRefusedAtInstall(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	s.must(s.project, "install", coreBin)
	before := snapshot(t, s.project)
	invalid, _ := wrapperCore(t, s.root, "core-protocol-0", "1", "0")
	s.expectRefusal(s.project, "unsupported or invalid core management info", "install", invalid)
	assertSame(t, "invalid protocol-0 install", before, snapshot(t, s.project))
}

// C-15 (NOPROTECT N-3): without a TTY an install is never prompted and never
// refused for protection; a prebuilt core installs at once.
func TestC15NoPromptWithoutTTY(t *testing.T) {
	s := newSandbox(t)
	s.installEntry()
	s.initProject()
	start := time.Now()
	c := exec.Command(s.teamup(), "install", coreBin)
	c.Dir, c.Env = s.project, s.env
	c.Stdin = nil
	done := make(chan error, 1)
	var out []byte
	go func() {
		var err error
		out, err = c.CombinedOutput()
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil || time.Since(start) > 10*time.Second {
			t.Fatalf("want an install without a prompt within 10s; got err %v after %v\n%s", err, time.Since(start), out)
		}
	case <-time.After(30 * time.Second):
		_ = c.Process.Kill()
		t.Fatal("install waited for input")
	}
}

// A-1 (NOPROTECT, owner's path, launcher and room arm): a project the base
// launcher protected. With the hand step (`protect off` with the base
// launcher) the candidate's self-update and an install then run, the project
// reads, and the room starts. Without it, every launcher command of the
// candidate refuses with `unknown field "protected"`. NP_CANDIDATE names a
// git checkout of the candidate; the case skips without it. The page's release
// install (N-5) is `pluginpage` A-3; the worker conversation across an
// upgrade is the owner-path case of the install's rehearsal.
func TestA1OwnerPathProtectOffThenSelfUpdate(t *testing.T) {
	candidate := os.Getenv("NP_CANDIDATE")
	if candidate == "" {
		t.Skip("NP_CANDIDATE (a checkout of the candidate) is not set")
	}
	s := newSandbox(t)
	s.installEntry() // the base launcher
	s.initProject()
	s.must(s.project, "install", "--from", s.checkout("base"))
	s.must(s.project, "protect", "on")
	if raw, _ := os.ReadFile(filepath.Join(s.project, ".teamup", "project.json")); !strings.Contains(string(raw), `"protected": true`) && !strings.Contains(string(raw), `"protected":true`) {
		t.Fatalf("fixture precondition: the project is protected:\n%s", raw)
	}
	// The owner's existing data: a running room with its member and messages (Alice's A-1 oracle).
	s.must(s.project, "server", "up", "-d")
	counts := func() (members, messages int) {
		var m struct {
			Members []struct {
				ID string `json:"id"`
			} `json:"members"`
		}
		if err := json.Unmarshal([]byte(s.must(s.project, "chat", "members", "--json")), &m); err != nil {
			t.Fatalf("chat members --json: %v", err)
		}
		var c struct {
			Channels []struct {
				ID string `json:"id"`
			} `json:"channels"`
		}
		if err := json.Unmarshal([]byte(s.must(s.project, "chat", "channels", "--json")), &c); err != nil || len(c.Channels) == 0 {
			t.Fatalf("chat channels --json: %v", err)
		}
		var h struct {
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
		}
		if err := json.Unmarshal([]byte(s.must(s.project, "chat", "history", "--channel", c.Channels[0].ID, "--json")), &h); err != nil {
			t.Fatalf("chat history --json: %v", err)
		}
		return len(m.Members), len(h.Messages)
	}
	var channel, owner string
	{
		var c struct {
			Channels []struct {
				ID string `json:"id"`
			} `json:"channels"`
		}
		_ = json.Unmarshal([]byte(s.must(s.project, "chat", "channels", "--json")), &c)
		var m struct {
			Members []struct {
				ID string `json:"id"`
			} `json:"members"`
		}
		_ = json.Unmarshal([]byte(s.must(s.project, "chat", "members", "--json")), &m)
		if len(c.Channels) == 0 || len(m.Members) == 0 {
			t.Fatal("fixture precondition: the room has a channel and a member")
		}
		channel, owner = c.Channels[0].ID, m.Members[0].ID
	}
	for _, text := range []string{"np before 1", "np before 2", "np before 3"} {
		s.must(s.project, "chat", "send", "--channel", channel, "--to", owner, "--text", text, "--priority", "normal", "--json")
	}
	membersBefore, messagesBefore := counts()
	if messagesBefore != 3 || membersBefore < 1 {
		t.Fatalf("fixture precondition: the room holds its member and three messages, got %d members and %d messages", membersBefore, messagesBefore)
	}
	s.must(s.project, "server", "down")
	// The arm without the hand step: a byte copy of the protected project.
	unhanded := filepath.Join(s.root, "unhanded project")
	if out, err := exec.Command("cp", "-a", s.project, unhanded).CombinedOutput(); err != nil {
		t.Fatalf("copy the protected project: %v\n%s", err, out)
	}
	// The hand step, with the base launcher.
	s.must(s.project, "protect", "off")
	// The candidate's self-update.
	if out, errOut, code := s.runExe(candidate, "go", "run", "./cmd/teamup", "self-update", "--from", candidate); code != 0 {
		t.Fatalf("candidate self-update: exit %d\n%s%s", code, out, errOut)
	}
	// With the hand step: the binding reads, an install works and the room starts.
	if out, errOut, code := s.run(s.project, "version"); code != 0 || strings.Contains(out+errOut, "unknown field") {
		t.Fatalf("version in the project after the hand step: exit %d\n%s%s", code, out, errOut)
	}
	s.must(s.project, "install", "--from", candidate)
	s.must(s.project, "server", "up", "-d")
	if out, errOut, code := s.run(s.project, "server", "status"); code != 0 {
		t.Fatalf("the room is up after the upgrade: exit %d\n%s%s", code, out, errOut)
	}
	if members, messages := counts(); members != membersBefore || messages != messagesBefore {
		t.Errorf("the owner's data after the upgrade: %d members and %d messages, want %d and %d", members, messages, membersBefore, messagesBefore)
	}
	s.must(s.project, "server", "down")
	// Without the hand step every command refuses on the unknown field.
	for _, args := range [][]string{{"version"}, {"server", "status"}} {
		out, errOut, code := s.run(unhanded, args...)
		if code == 0 || !strings.Contains(out+errOut, `unknown field "protected"`) {
			t.Errorf("teamup %v in the project that was not made unprotected: exit %d, want a refusal naming unknown field \"protected\"\n%s%s", args, code, out, errOut)
		}
	}
}
