//go:build acceptance

// Package pluginsettings drives the compiled teamup entry, a real room and the
// real Web UI launcher against a disposable HOME and a scratch project. No
// native app, model call or credential is involved, and the live room and the
// shared mock port are never touched.
package pluginsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
)

var (
	setupOnce  sync.Once
	setupErr   error
	moduleRoot string
	sharedRoot string
	entryBin   string
	coreBin    string
	goEnv      []string
)

// plugins built once from the checkout under test; bundles are assembled per
// case from them, the way a release bundle is: manifest, notices, schemas,
// config-defaults and the program. The Web UI's page assets are committed, so
// no npm step is needed.
var pluginPrograms = map[string]string{}

func scratchParent() string {
	if dir := os.Getenv("PS_SCRATCH"); dir != "" {
		return dir
	}
	return "/home/foo/Documents/Project/teamup-work/scratch/at543"
}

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
		if err = os.MkdirAll(scratchParent(), 0o700); err != nil {
			setupErr = err
			return
		}
		sharedRoot, err = os.MkdirTemp(scratchParent(), "s-")
		if err != nil {
			setupErr = err
			return
		}
		entryBin = filepath.Join(sharedRoot, "teamup")
		coreBin = filepath.Join(sharedRoot, "teamup-core")
		builds := []struct{ out, dir, pkg string }{
			{entryBin, moduleRoot, "./cmd/teamup"},
			{coreBin, moduleRoot, "./cmd/teamup-core"},
			{filepath.Join(sharedRoot, "teamup-session-manager"), filepath.Join(moduleRoot, "plugins", "session-manager"), "./cmd/teamup-session-manager"},
			{filepath.Join(sharedRoot, "teamup-webui"), filepath.Join(moduleRoot, "plugins", "webui"), "./cmd/teamup-webui"},
		}
		for _, b := range builds {
			cmd := exec.Command("go", "build", "-o", b.out, b.pkg)
			cmd.Dir, cmd.Env = b.dir, append(os.Environ(), goEnv...)
			if data, err := cmd.CombinedOutput(); err != nil {
				setupErr = errors.New("build " + b.pkg + ": " + err.Error() + "\n" + string(data))
				return
			}
		}
		pluginPrograms["session-manager"] = filepath.Join(sharedRoot, "teamup-session-manager")
		pluginPrograms["webui"] = filepath.Join(sharedRoot, "teamup-webui")
	})
	if setupErr != nil {
		t.Fatal(setupErr)
	}
}

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	code := m.Run()
	if sharedRoot != "" && os.Getenv("PS_KEEP") == "" {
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

// newSandbox makes a disposable HOME and an initialised project with the
// plugin-aware core installed and the plain `teamup` entry on its path. The
// plugins are not installed yet.
func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	shared(t)
	root, err := os.MkdirTemp(scratchParent(), "c-")
	if err != nil {
		t.Fatal(err)
	}
	s := &sandbox{t: t, root: root, home: filepath.Join(root, "h"), project: filepath.Join(root, "p")}
	for _, dir := range []string{s.home, s.project, filepath.Join(root, "r")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TEAMUP_") {
			s.env = append(s.env, entry)
		}
	}
	s.env = append(s.env, goEnv...)
	s.env = append(s.env, "HOME="+s.home, "XDG_CONFIG_HOME="+filepath.Join(root, "x"),
		"XDG_DATA_HOME="+filepath.Join(root, "d"), "XDG_STATE_HOME="+filepath.Join(root, "t"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "r"), "TMPDIR="+root, "TERM=dumb", "BROWSER=true")
	t.Cleanup(func() {
		_, _, _ = s.run("web", "stop")
		_, _, _ = s.run("stop", "--force")
		if !t.Failed() && os.Getenv("PS_KEEP") == "" {
			_ = os.RemoveAll(root)
		} else {
			t.Logf("retained scratch evidence: %s", root)
		}
	})
	if err := os.MkdirAll(s.localBin(), 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, entryBin, s.teamup(), 0o755)
	s.must("init", ".")
	s.must("install", coreBin)
	return s
}

func (s *sandbox) localBin() string { return filepath.Join(s.home, ".local", "bin") }
func (s *sandbox) teamup() string   { return filepath.Join(s.localBin(), "teamup") }
func (s *sandbox) config(name string) string {
	return filepath.Join(s.project, ".teamup", "config", name)
}

// installPlugins installs the named bundles (webui, session-manager) with the
// real `teamup install <bundle>`.
func (s *sandbox) installPlugins(names ...string) {
	s.t.Helper()
	for _, name := range names {
		s.must("install", s.bundle(name))
	}
}

// bundle assembles a plugin bundle from the checkout under test.
func (s *sandbox) bundle(name string) string {
	s.t.Helper()
	dir := filepath.Join(s.root, "b-"+name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		s.t.Fatal(err)
	}
	module := filepath.Join(moduleRoot, "plugins", name)
	for _, f := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		if _, err := os.Stat(filepath.Join(module, f)); err == nil {
			copyFile(s.t, filepath.Join(module, f), filepath.Join(dir, f), 0o644)
		}
	}
	for _, sub := range []string{"schemas", "config-defaults"} {
		if st, err := os.Stat(filepath.Join(module, sub)); err == nil && st.IsDir() {
			copyTree(s.t, filepath.Join(module, sub), filepath.Join(dir, sub))
		}
	}
	copyFile(s.t, pluginPrograms[name], filepath.Join(dir, "teamup-"+name), 0o755)
	return dir
}

func (s *sandbox) run(args ...string) (stdout, stderr string, code int) {
	return s.runIn(s.project, args...)
}

func (s *sandbox) runIn(dir string, args ...string) (stdout, stderr string, code int) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, s.teamup(), args...)
	c.Dir, c.Env = dir, s.env
	var o, e bytes.Buffer
	c.Stdout, c.Stderr = &o, &e
	err := c.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		s.t.Fatalf("run %v: %v", args, err)
	}
	return o.String(), e.String(), code
}

func (s *sandbox) must(args ...string) string {
	s.t.Helper()
	out, errOut, code := s.run(args...)
	if code != 0 {
		s.t.Fatalf("teamup %v exited %d\nstdout:\n%s\nstderr:\n%s", args, code, out, errOut)
	}
	return out + errOut
}

// refused runs a command that must exit 1 and returns stdout and stderr.
func (s *sandbox) refused(args ...string) (stdout, stderr string) {
	s.t.Helper()
	out, errOut, code := s.run(args...)
	if code != 1 {
		s.t.Fatalf("teamup %v exited %d, want 1\nstdout:\n%s\nstderr:\n%s", args, code, out, errOut)
	}
	return out, errOut
}

// fileJSON reads a config file as a generic object, so oracles read the
// documented key names and never the product's Go types.
func (s *sandbox) fileJSON(name string) map[string]any {
	s.t.Helper()
	data, err := os.ReadFile(s.config(name))
	if err != nil {
		s.t.Fatalf("%s: %v", name, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		s.t.Fatalf("%s is not a JSON object: %v\n%s", name, err, data)
	}
	return doc
}

func (s *sandbox) fileBytes(name string) []byte {
	s.t.Helper()
	data, err := os.ReadFile(s.config(name))
	if err != nil {
		s.t.Fatalf("%s: %v", name, err)
	}
	return data
}

func (s *sandbox) configNames() []string {
	s.t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.project, ".teamup", "config"))
	if err != nil {
		s.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() {
			n += "/"
		}
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// webStatus reads `teamup web status --json`; ok is false when the page isn't
// running.
func (s *sandbox) webStatus() (address string, ok bool) {
	s.t.Helper()
	out, _, code := s.run("web", "status", "--json")
	if code != 0 {
		return "", false
	}
	var doc struct {
		State   string `json:"state"`
		Address string `json:"address"`
	}
	if json.Unmarshal([]byte(out), &doc) != nil || doc.State != "running" {
		return "", false
	}
	return doc.Address, true
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func copyFile(t *testing.T, src, dst string, mode os.FileMode) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		copyFile(t, path, target, 0o644)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// snapshot records every file under root with its bytes, so before and after
// are compared byte for byte. Sockets are skipped.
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
		case info.IsDir():
			out[rel] = "dir"
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(path)
			out[rel] = "link " + target
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[rel] = string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameSnapshot(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	var diffs []string
	for p, v := range before {
		if got, ok := after[p]; !ok {
			diffs = append(diffs, "removed "+p)
		} else if got != v {
			diffs = append(diffs, "changed "+p)
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			diffs = append(diffs, "added "+p)
		}
	}
	sort.Strings(diffs)
	if len(diffs) > 0 {
		t.Fatalf("%s: not byte-identical:\n%s", what, strings.Join(diffs, "\n"))
	}
}
