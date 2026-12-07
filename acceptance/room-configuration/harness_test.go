//go:build acceptance

// These acceptance cases exercise room configuration on a real server.
// It invokes the exact core build directly: the launcher installation cannot mask a fail-before result.
package p2config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/4piu/agent-teamup/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/coreinstall"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const actionTimeout = 10 * time.Second

var binary string

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	binary = os.Getenv("CONFIG_FIXTURE_BINARY")
	if !filepath.IsAbs(binary) {
		fmt.Fprintln(os.Stderr, "CONFIG_FIXTURE_BINARY must name the absolute exact teamup-core build under test")
		os.Exit(2)
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() {
		fmt.Fprintf(os.Stderr, "CONFIG_FIXTURE_BINARY is not a regular file: %v\n", err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func scratchParent() string {
	if root := os.Getenv("CONFIG_FIXTURE_SCRATCH"); root != "" {
		return root
	}
	return "/home/foo/Documents/Project/teamup-work/scratch/room-configuration"
}

type fixture struct {
	t             *testing.T
	root, project string
	env           []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if err := os.MkdirAll(scratchParent(), 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(scratchParent(), "case-")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, root: root, project: filepath.Join(root, "project")}
	for _, path := range []string{f.project, filepath.Join(root, "home"), filepath.Join(root, "run")} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.env = append(os.Environ(),
		"HOME="+filepath.Join(root, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR="+filepath.Join(root, "run"),
		"TMPDIR="+root,
		"TEAMUP_ENABLE_TEST_COMMANDS=1",
	)
	t.Cleanup(func() {
		_, _, _ = f.run("stop", "--force")
		if !t.Failed() && os.Getenv("CONFIG_FIXTURE_KEEP") == "" {
			_ = os.RemoveAll(root)
		} else {
			t.Logf("retained room configuration scratch evidence: %s", root)
		}
	})
	f.must("init", f.project)
	f.installSelectedCore()
	return f
}

func (f *fixture) selectedCore() string {
	return filepath.Join(f.project, ".teamup", "programs", "core", toolchain.ProgramName("teamup-core"))
}

// installSelectedCore uses the baseline core installer directly. It does not
// invoke the shipping entry manager. The selected bytes, toolchain record and build
// identity are verified before any room-start action can run.
func (f *fixture) installSelectedCore() {
	f.t.Helper()
	digest, err := toolchain.SHA256File(binary)
	if err != nil {
		f.t.Fatal(err)
	}
	expected := os.Getenv("CONFIG_FIXTURE_EXPECTED_SHA256")
	if expected == "" {
		f.t.Fatal("CONFIG_FIXTURE_EXPECTED_SHA256 must pin the authorized baseline artifact")
	}
	if digest != expected {
		f.t.Fatalf("CONFIG_FIXTURE_BINARY SHA-256 %s, expected authorized baseline %s", digest, expected)
	}
	sourceIdentity, err := toolchain.ProbeCore(binary)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := coreinstall.Install(coreinstall.Options{
		ProjectRoot: f.project, BinaryPath: binary, ExpectedSHA256: expected,
		SourceKind: "local", CallerDir: f.project,
	}); err != nil {
		f.t.Fatalf("select exact baseline core: %v", err)
	}
	selected := f.selectedCore()
	if err := toolchain.VerifyCore(f.project, selected); err != nil {
		f.t.Fatalf("verify selected core and toolchain record: %v", err)
	}
	selectedDigest, err := toolchain.SHA256File(selected)
	if err != nil {
		f.t.Fatal(err)
	}
	selectedIdentity, err := toolchain.ProbeCore(selected)
	if err != nil {
		f.t.Fatal(err)
	}
	if selectedDigest != digest || selectedIdentity != sourceIdentity {
		f.t.Fatalf("selected core changed identity: source sha=%s identity=%+v; selected sha=%s identity=%+v", digest, sourceIdentity, selectedDigest, selectedIdentity)
	}
	f.t.Logf("fixture precondition: selected core=%s sha256=%s version=%s commit=%s build_time=%s", selected, selectedDigest, selectedIdentity.Version, selectedIdentity.Commit, selectedIdentity.BuildTime)
}

func (f *fixture) executable() string {
	if info, err := os.Lstat(f.selectedCore()); err == nil && info.Mode().IsRegular() {
		return f.selectedCore()
	}
	return binary
}

func (f *fixture) run(args ...string) (stdout, stderr string, code int) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
	defer cancel()
	executable := f.executable()
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir, cmd.Env = f.project, f.env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		f.t.Fatalf("Room configuration action exceeded %s: %s %s", actionTimeout, executable, strings.Join(args, " "))
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		f.t.Fatalf("run %s %v: %v", executable, args, err)
	}
	return out.String(), errOut.String(), code
}

func (f *fixture) must(args ...string) string {
	f.t.Helper()
	out, errOut, code := f.run(args...)
	if code != 0 {
		f.t.Fatalf("%s %v exited %d\nstdout:\n%s\nstderr:\n%s", f.executable(), args, code, out, errOut)
	}
	return out + errOut
}

func (f *fixture) configDir() string {
	return filepath.Join(f.project, ".teamup", "config")
}
