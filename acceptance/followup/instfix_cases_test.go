//go:build acceptance

package followup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// INSTFIX, dev-notes 88f5f91: eight slice-level CLI/server cases. Every
// installation, HOME, source fixture and signal target belongs to this test.
func ifWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}
func ifRun(t *testing.T, f *fixture, exe string, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = f.project
	cmd.Env = f.env
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("command timeout: %s %v", exe, args)
	}
	code := 0
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	t.Logf("command %s %v exit=%d output=%s", exe, args, code, out)
	return string(out), code
}
func ifEntry(t *testing.T) string {
	t.Helper()
	p := os.Getenv("IF_ENTRY")
	if !filepath.IsAbs(p) {
		t.Fatal("IF_ENTRY must pin the exact built launcher")
	}
	return p
}
func ifSource(t *testing.T) string {
	t.Helper()
	p := os.Getenv("IF_SOURCE")
	if !filepath.IsAbs(p) {
		t.Fatal("IF_SOURCE must pin the source checkout")
	}
	return p
}
func ifFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.env = append(f.env, "GOCACHE="+os.Getenv("GOCACHE"), "GOMODCACHE="+os.Getenv("GOMODCACHE"))
	return f
}
func ifCheckout(t *testing.T, f *fixture) string {
	t.Helper()
	s := filepath.Join(f.root, "source")
	ifWrite(t, filepath.Join(s, "go.mod"), []byte("module instfixfixture\n\ngo 1.27\n"), 0600)
	for _, name := range []string{"teamup", "teamup-core"} {
		ifWrite(t, filepath.Join(s, "cmd", name, "main.go"), []byte("package main\nimport \"os\"\nfunc main(){os.Exit(1)}\n"), 0600)
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "."}, {"-c", "user.name=INSTFIX", "-c", "user.email=instfix@example.invalid", "commit", "--quiet", "-m", "fixture"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = s
		cmd.Env = f.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture git: %v %s", err, out)
		}
	}
	return s
}

func TestINSTFIXA1BrokenSelfUpdateKeepsLauncher(t *testing.T) {
	f := ifFixture(t)
	entry := ifEntry(t)
	old, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(f.root, "home/.local/bin/teamup")
	ifWrite(t, destination, old, 0755)
	out, code := ifRun(t, f, entry, "self-update", "--from", ifCheckout(t, f))
	after, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if code == 0 || !strings.Contains(out, "self-update: the built launcher doesn't run.") || !bytes.Equal(old, after) {
		t.Fatalf("install.md §4.3: exit=%d old_sha=%x new_sha=%x output=%s", code, sha256.Sum256(old), sha256.Sum256(after), out)
	}
}

type ifCopy struct {
	cmd    *exec.Cmd
	done   chan error
	output *os.File
}

func ifStart(t *testing.T, f *fixture, source, label string) *ifCopy {
	t.Helper()
	out, err := os.Create(filepath.Join(f.root, label+".log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(ifEntry(t), "install", "--from", source, "--core")
	cmd.Dir = f.project
	cmd.Env = f.env
	cmd.Stdout = out
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &ifCopy{cmd: cmd, done: make(chan error, 1), output: out}
	go func() { p.done <- cmd.Wait(); out.Close() }()
	t.Logf("owned %s PID=%d", label, cmd.Process.Pid)
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = cmd.Process.Kill()
			select {
			case <-p.done:
			case <-time.After(5 * time.Second):
				t.Error("owned install did not exit")
			}
		}
	})
	return p
}
func ifSlowSource(t *testing.T, f *fixture) (string, *os.File) {
	t.Helper()
	source := ifCheckout(t, f)
	gate := filepath.Join(source, "00-copy-gate")
	// git omits an untracked FIFO. Track the regular source entry first,
	// then replace only its fixture read with the controlled pipe.
	ifWrite(t, gate, []byte("slow source fixture\n"), 0600)
	for _, args := range [][]string{{"add", "00-copy-gate"}, {"-c", "user.name=INSTFIX", "-c", "user.email=instfix@example.invalid", "commit", "--quiet", "-m", "track copy fixture"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = source, f.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("track copy fixture: %v %s", err, out)
		}
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(gate, 0600); err != nil {
		t.Fatal(err)
	}
	// A fixture-only pipe injects a slow source read. No product file or copy
	// loop is replaced. The keeper prevents EOF until we release the copy.
	keeper, err := os.OpenFile(gate, os.O_RDWR|syscall.O_NONBLOCK, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { keeper.Close() })
	return source, keeper
}
func ifWaitCopy(t *testing.T, f *fixture) string {
	t.Helper()
	root := filepath.Join(f.root, "home/.cache/teamup/build")
	var stage string
	f.waitFor(10*time.Second, func() bool {
		dirs, _ := filepath.Glob(filepath.Join(root, "run-*"))
		for _, dir := range dirs {
			if _, err := os.Stat(filepath.Join(dir, "00-copy-gate")); err == nil {
				stage = dir
				return true
			}
		}
		return false
	}, "source copy reached controlled slow read")
	t.Logf("owned staging folder=%s", stage)
	return stage
}
func ifFinish(t *testing.T, p *ifCopy) {
	t.Helper()
	select {
	case err := <-p.done:
		t.Logf("owned install exit=%v", err)
		p.done <- err
	case <-time.After(30 * time.Second):
		t.Fatal("owned installer failed to finish")
	}
}
func TestINSTFIXA2ConcurrentCopiesKeepFirstFolder(t *testing.T) {
	f := ifFixture(t)
	source, keeper := ifSlowSource(t, f)
	first := ifStart(t, f, source, "first")
	stage := ifWaitCopy(t, f)
	time.Sleep(time.Second)
	second := ifStart(t, f, source, "second")
	survives := true
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(stage); err != nil {
			survives = false
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	keeper.Close()
	ifFinish(t, first)
	ifFinish(t, second)
	if !survives {
		t.Fatalf("install.md §5.3: second install deleted first run's folder %s while its copy was active", stage)
	}
}
func TestINSTFIXA3SIGTERMCopyRemovesRunFolder(t *testing.T) {
	f := ifFixture(t)
	source, keeper := ifSlowSource(t, f)
	p := ifStart(t, f, source, "signalled")
	stage := ifWaitCopy(t, f)
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	keeper.Close()
	ifFinish(t, p)
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatalf("install.md §5.3.5: run folder survives SIGTERM during copy: %s (%v)", stage, err)
	}
}
func TestINSTFIXA4SourceCoreInstallRefreshesOwnedPlugin(t *testing.T) {
	f := ifFixture(t)
	entry := ifEntry(t)
	f.env = append(f.env, "TEAMUP_MANAGER_EXECUTABLE="+entry)
	f.must("connector", "opencode", "install")
	path := filepath.Join(f.project, ".opencode/plugins/teamup.js")
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "// Code generated by Teamup. DO NOT EDIT.\n// teamup-opencode-plugin:v1 sha256:"
	if !bytes.HasPrefix(current, []byte(prefix)) {
		t.Fatal("fixture: current owned plugin header missing")
	}
	older := append(append([]byte(nil), current[len(prefix)+64+2:]...), []byte("\n// older INSTFIX bundle\n")...)
	stale := append([]byte(prefix+fmt.Sprintf("%x", sha256.Sum256(older))+"\n\n"), older...)
	ifWrite(t, path, stale, 0600)
	out, code := ifRun(t, f, entry, "install", "--from", ifSource(t), "--core")
	if code != 0 {
		t.Fatalf("source install failed: %s", out)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, current) {
		t.Fatal("install.md §9.5: source core install did not refresh owned plugin to new core rendering")
	}
}
func TestINSTFIXA5VersionOriginsAndOrder(t *testing.T) {
	f := ifFixture(t)
	path := filepath.Join(f.teamup(), "toolchain.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatal("fixture pin invalid")
	}
	commit := strings.Repeat("a", 40)
	digest := strings.Repeat("0", 64)
	origins := map[string]map[string]any{"teamup.a": {"kind": "dir", "path": f.root + "/checkout", "commit": commit, "dirty": false}, "teamup.m": {"kind": "local", "path": f.root + "/local", "commit": nil, "dirty": nil}, "teamup.z": {"kind": "release", "path": "plugin@1.2.3", "commit": nil, "dirty": nil}}
	plugins := map[string]any{}
	revisions := map[string]int{}
	for id, origin := range origins {
		p := map[string]any{"source": origin, "version": "1.2.3", "revision": 1, "manifest": ".teamup/programs/plugins/" + id + "/1/" + digest + "/manifest.json", "manifest_sha256": digest, "bundle_sha256": digest, "executable_sha256": digest}
		if origin["kind"] == "release" {
			p["archive_sha256"] = digest
		}
		plugins[id] = p
		revisions[id] = 1
	}
	doc["plugins"] = plugins
	doc["plugin_revisions"] = revisions
	data, _ := json.Marshal(doc)
	ifWrite(t, path, data, 0600)
	out, code := ifRun(t, f, ifEntry(t), "version")
	want := []string{"teamup.a from " + f.root + "/checkout at " + commit[:12], "teamup.m from " + f.root + "/local (local, origin unknown)", "teamup.z from plugin@1.2.3 (release, origin unknown)"}
	previous := -1
	for _, line := range want {
		i := strings.Index(out, line+"\n")
		if code != 0 || i < 0 || i <= previous {
			t.Fatalf("install.md §8.2: missing/wrong/unsorted origin line %q; exit=%d output=%s", line, code, out)
		}
		previous = i
	}
}
func TestINSTFIXA6MissingAttachmentBackupExitOne(t *testing.T) {
	f := ifFixture(t)
	f.up()
	owner := f.operator()
	member, _ := f.connectOrFatal("instfix-attachment", "INSTFIX attachment recipient")
	m := f.post(f.sender(), f.channelID(owner), member, "INSTFIX missing attachment", []byte("owned test file"))
	if len(m.Attachments) != 1 {
		t.Fatal("fixture attachment missing")
	}
	f.down()
	id := m.Attachments[0]
	if err := os.Remove(filepath.Join(f.teamup(), "data/attachments", id)); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(f.root, "backup")
	out, errOut, code := f.run("backup", "--to", target)
	text := out + errOut
	want := fmt.Sprintf("Backed up to %s, but 1 attachment(s) were already missing from the room: %s.", target, id)
	if code != 1 || !strings.Contains(text, want) {
		t.Fatalf("install.md §10.7: want exit1 and %q; got exit%d %s", want, code, text)
	}
}
func TestINSTFIXA7DestroyRecognizesAttachmentAndHostStores(t *testing.T) {
	f := ifFixture(t)
	attachment := filepath.Join(f.teamup(), "data/attachments/att_instfix")
	host := filepath.Join(f.teamup(), "data/host/host.sqlite3")
	ifWrite(t, attachment, []byte("owned attachment"), 0600)
	if err := os.MkdirAll(filepath.Dir(host), 0700); err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(ifSource(t), "plugins/session-manager/internal/worker/host-store.sql"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", host)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := f.run("destroy", "--yes")
	if code != 0 {
		t.Fatalf("destroy exit%d: %s %s", code, out, errOut)
	}
	for _, path := range []string{attachment, host} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("install.md §13.1: recognized data remains: %s (%v); output=%s%s", path, err, out, errOut)
		}
	}
	if strings.Contains(out+errOut, "unrecognised") || strings.Contains(out+errOut, "unrecognized") {
		t.Fatalf("recognized attachment/host listed as unknown: %s%s", out, errOut)
	}
}
func TestINSTFIXA8DirectCoreReportsAbsoluteLauncher(t *testing.T) {
	f := ifFixture(t)
	dir := filepath.Join(f.root, "bin")
	entry := filepath.Join(dir, "teamup")
	data, err := os.ReadFile(ifEntry(t))
	if err != nil {
		t.Fatal(err)
	}
	ifWrite(t, entry, data, 0755)
	f.env = append(f.env, "TEAMUP_MANAGER_EXECUTABLE=", "PATH="+dir+":"+os.Getenv("PATH"))
	out, errOut, code := f.run("connector", "codex", "install")
	text := out + errOut
	if code != 0 || !strings.Contains(text, "Setup files point to "+entry+".") {
		t.Fatalf("setup path must name existing absolute launcher on PATH; exit%d output=%s", code, text)
	}
}
