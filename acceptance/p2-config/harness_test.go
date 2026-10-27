//go:build acceptance

// Package p2config owns the real-server acceptance cases for AT-208/P2.
// It invokes the exact core build directly: P1's entry installation is not a
// precondition and therefore cannot mask a P2 fail-before result.
package p2config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const actionTimeout = 10 * time.Second

var binary string

func TestMain(m *testing.M) {
	binary = os.Getenv("P2_BINARY")
	if !filepath.IsAbs(binary) {
		fmt.Fprintln(os.Stderr, "P2_BINARY must name the absolute exact teamup-core build under test")
		os.Exit(2)
	}
	if info, err := os.Stat(binary); err != nil || !info.Mode().IsRegular() {
		fmt.Fprintf(os.Stderr, "P2_BINARY is not a regular file: %v\n", err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func scratchParent() string {
	if root := os.Getenv("P2_SCRATCH"); root != "" {
		return root
	}
	return "/home/foo/Documents/Project/teamup-work/scratch/P2"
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
		_, _, _ = f.run("server", "down", "--force")
		if !t.Failed() && os.Getenv("P2_KEEP") == "" {
			_ = os.RemoveAll(root)
		} else {
			t.Logf("retained P2 scratch evidence: %s", root)
		}
	})
	f.must("init", f.project)
	return f
}

func (f *fixture) run(args ...string) (stdout, stderr string, code int) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir, cmd.Env = f.project, f.env
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		f.t.Fatalf("P2 action exceeded %s: %s %s", actionTimeout, binary, strings.Join(args, " "))
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		f.t.Fatalf("run %s %v: %v", binary, args, err)
	}
	return out.String(), errOut.String(), code
}

func (f *fixture) must(args ...string) string {
	f.t.Helper()
	out, errOut, code := f.run(args...)
	if code != 0 {
		f.t.Fatalf("%s %v exited %d\nstdout:\n%s\nstderr:\n%s", binary, args, code, out, errOut)
	}
	return out + errOut
}

func (f *fixture) configDir() string {
	return filepath.Join(f.project, ".teamup", "config")
}
