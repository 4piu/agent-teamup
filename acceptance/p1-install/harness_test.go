//go:build acceptance

// Package p1install exercises the compiled teamup entry against disposable
// HOME folders and clean scratch checkouts. No native app, model or credential
// is involved, and the live room is never touched.
package p1install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/4piu/agent-teamup/testenv"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Exact texts from contract P1 (frozen). A change here is a contract change.
const (
	pathHint         = "Add ~/.local/bin to your PATH to run teamup from anywhere."
	notCheckoutText  = "--from needs a git checkout of Teamup."
	unsupportedText  = "This source isn't supported yet. Use --from <folder>."
	protectedText    = "This project is protected. Add --confirm-protected to install into it."
	dirtyText        = "This build has uncommitted changes. Commit them first; a protected project only takes committed builds."
	unknownOriginTxt = "This build's origin is unknown. A protected project only takes builds made with --from."
	entryOldText     = "This project needs a newer teamup command. Run: teamup self-update --from <folder>."
	coreOldText      = "This project's Teamup is older than this teamup command supports. Reinstall it: teamup install --from <folder>."
)

var (
	setupOnce  sync.Once
	setupErr   error
	moduleRoot string
	entryBin   string // an entry built once from the checkout under test
	coreBin    string // a core built once from the checkout under test
	sharedRoot string
	goEnv      []string
)

// shared builds the entry and core once. They are the prebuilt inputs; the
// product build under test is always `install --from` / `self-update --from`.
func shared(t *testing.T) {
	t.Helper()
	setupOnce.Do(func() {
		out, err := exec.Command("go", "env", "GOMOD", "GOMODCACHE", "GOCACHE", "GOROOT").Output()
		if err != nil {
			setupErr = err
			return
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		moduleRoot = filepath.Dir(lines[0])
		goEnv = []string{"GOMODCACHE=" + lines[1], "GOCACHE=" + lines[2], "GOROOT=" + lines[3],
			"GOWORK=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0"}
		sharedRoot, err = os.MkdirTemp(scratchParent(), "p1-shared-")
		if err != nil {
			setupErr = err
			return
		}
		entryBin = filepath.Join(sharedRoot, "teamup")
		coreBin = filepath.Join(sharedRoot, "teamup-core")
		for out, pkg := range map[string]string{entryBin: "./cmd/teamup", coreBin: "./cmd/teamup-core"} {
			cmd := exec.Command("go", "build", "-o", out, pkg)
			cmd.Dir, cmd.Env = moduleRoot, append(os.Environ(), goEnv...)
			if data, err := cmd.CombinedOutput(); err != nil {
				setupErr = errors.New("build " + pkg + ": " + err.Error() + "\n" + string(data))
				return
			}
		}
	})
	if setupErr != nil {
		t.Fatal(setupErr)
	}
}

func scratchParent() string {
	if dir := os.Getenv("P1_SCRATCH"); dir != "" {
		return dir
	}
	return os.TempDir()
}

// TestMain removes the shared builds after the whole run.
func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	code := m.Run()
	if sharedRoot != "" && os.Getenv("P1_KEEP") == "" {
		_ = os.RemoveAll(sharedRoot)
	}
	os.Exit(code)
}

type sandbox struct {
	t       *testing.T
	root    string
	home    string
	project string
	env     []string
}

// newSandbox makes a disposable HOME and an empty project folder. The entry is
// not installed; callers that need plain `teamup` call installEntry.
func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	shared(t)
	root, err := os.MkdirTemp(scratchParent(), "home-")
	if err != nil {
		t.Fatal(err)
	}
	s := &sandbox{t: t, root: root, home: filepath.Join(root, "home"), project: filepath.Join(root, "project with space")}
	for _, dir := range []string{s.home, s.project, filepath.Join(root, "run")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s.env = append(os.Environ(), goEnv...)
	s.env = append(s.env, "HOME="+s.home, "XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_DATA_HOME="+filepath.Join(root, "data"), "XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "run"), "TMPDIR="+root)
	t.Cleanup(func() {
		if _, err := os.Stat(s.teamup()); err == nil {
			_, _, _ = s.run(s.project, "server", "down", "--force")
		}
		if !t.Failed() && os.Getenv("P1_KEEP") == "" {
			_ = os.RemoveAll(root)
		} else {
			t.Logf("retained scratch evidence: %s", root)
		}
	})
	return s
}

func (s *sandbox) localBin() string { return filepath.Join(s.home, ".local", "bin") }
func (s *sandbox) teamup() string   { return filepath.Join(s.localBin(), "teamup") }
func (s *sandbox) buildRoot() string {
	return filepath.Join(s.home, ".cache", "teamup", "build")
}

// installEntry puts the shared entry at ~/.local/bin/teamup, as a finished
// self-update leaves it. C-1 alone drives the real self-update.
func (s *sandbox) installEntry() {
	s.t.Helper()
	if err := os.MkdirAll(s.localBin(), 0o755); err != nil {
		s.t.Fatal(err)
	}
	data, err := os.ReadFile(entryBin)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(s.teamup(), data, 0o755); err != nil {
		s.t.Fatal(err)
	}
}

// run executes the sandbox's installed entry (plain `teamup`) in dir.
func (s *sandbox) run(dir string, args ...string) (stdout, stderr string, code int) {
	return s.runExe(dir, s.teamup(), args...)
}

func (s *sandbox) runExe(dir, exe string, args ...string) (stdout, stderr string, code int) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, exe, args...)
	c.Dir, c.Env = dir, s.env
	var o, e bytes.Buffer
	c.Stdout, c.Stderr = &o, &e
	err := c.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		s.t.Fatalf("run %s %v: %v", exe, args, err)
	}
	return o.String(), e.String(), code
}

// must runs a command and fails with its whole output unless it exits 0.
func (s *sandbox) must(dir string, args ...string) string {
	s.t.Helper()
	out, errOut, code := s.run(dir, args...)
	if code != 0 {
		s.t.Fatalf("teamup %v in %s exited %d\nstdout:\n%s\nstderr:\n%s", args, dir, code, out, errOut)
	}
	return out + errOut
}

// initProject runs `teamup init` in the project folder.
func (s *sandbox) initProject() {
	s.t.Helper()
	s.must(s.project, "init", ".")
}

// expectRefusal asserts a non-zero exit whose output contains text exactly.
func (s *sandbox) expectRefusal(dir, text string, args ...string) string {
	s.t.Helper()
	out, errOut, code := s.run(dir, args...)
	all := out + errOut
	if code == 0 || !strings.Contains(all, text) {
		s.t.Fatalf("teamup %v: exit %d, want non-zero with exact text %q\nstdout:\n%s\nstderr:\n%s", args, code, text, out, errOut)
	}
	return all
}

// checkout makes a clean git clone of the repository under test, at its HEAD
// commit, in the sandbox. Edits are the caller's.
func (s *sandbox) checkout(name string) string {
	s.t.Helper()
	dir := filepath.Join(s.root, name)
	if out, err := exec.Command("git", "clone", "--quiet", "--no-hardlinks", moduleRoot, dir).CombinedOutput(); err != nil {
		s.t.Fatalf("clone checkout: %v\n%s", err, out)
	}
	return dir
}

func gitHead(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// editCore appends a valid but different declaration to a tracked core file,
// so the core executable changes while the checkout stays at the same commit.
func editCore(t *testing.T, checkout, marker string) {
	t.Helper()
	appendTo(t, filepath.Join(checkout, "cmd", "teamup-core", "main.go"), "\nconst p1Edit"+marker+" = \""+marker+"\"\n")
}

// breakBuild makes a package in the checkout fail to compile.
func breakBuild(t *testing.T, checkout, relative string) {
	t.Helper()
	appendTo(t, filepath.Join(checkout, relative), "\nvar p1BrokenBuild int = \"not an int\"\n")
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// snapshot records every entry under root (path, mode, content hash, link
// target) so before/after comparisons are byte-for-byte. Sockets are skipped.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSocket != 0:
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			out[rel] = "link " + target
		case info.IsDir():
			out[rel] = "dir " + info.Mode().Perm().String()
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			out[rel] = info.Mode().Perm().String() + " " + hex.EncodeToString(sum[:])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertSame(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	var diffs []string
	for path, v := range before {
		if got, ok := after[path]; !ok {
			diffs = append(diffs, "removed "+path)
		} else if got != v {
			diffs = append(diffs, "changed "+path)
		}
	}
	for path := range after {
		if _, ok := before[path]; !ok {
			diffs = append(diffs, "added "+path)
		}
	}
	sort.Strings(diffs)
	if len(diffs) > 0 {
		t.Fatalf("%s: project is not byte-identical:\n%s", what, strings.Join(diffs, "\n"))
	}
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// record decodes .teamup/toolchain.json generically, so the oracle reads the
// documented field names and never the product's Go types.
func (s *sandbox) record() map[string]any {
	s.t.Helper()
	data, err := os.ReadFile(filepath.Join(s.project, ".teamup", "toolchain.json"))
	if err != nil {
		s.t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		s.t.Fatal(err)
	}
	return doc
}

// objectAt returns the JSON object found by following keys from doc.
func objectAt(t *testing.T, doc map[string]any, path ...string) map[string]any {
	t.Helper()
	var cur any = doc
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("toolchain record has no %v", path)
		}
		cur = m[key]
	}
	m, ok := cur.(map[string]any)
	if !ok {
		t.Fatalf("toolchain record %v is %T, want an object", path, cur)
	}
	return m
}

func canonical(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func (s *sandbox) coreSHA() string {
	return sha256File(s.t, filepath.Join(s.project, ".teamup", "bin", "teamup-core"))
}

// buildFolders lists leftover folders under ~/.cache/teamup/build.
func (s *sandbox) buildFolders() []string {
	entries, err := os.ReadDir(s.buildRoot())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		s.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func killGroup(c *exec.Cmd) {
	if c.Process != nil {
		_ = syscall.Kill(-c.Process.Pid, syscall.SIGKILL)
	}
}

var syscallGroup = syscall.SysProcAttr{Setpgid: true}
