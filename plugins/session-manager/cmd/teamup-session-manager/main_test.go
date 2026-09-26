package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/codex"
)

func TestProxyModeRejectsIncompletePrivateLaunch(t *testing.T) {
	for _, test := range []struct {
		args []string
		env  map[string]string
		code int
	}{
		{nil, nil, 1},
		{[]string{"unknown"}, nil, 2},
		{[]string{"proxy"}, nil, 2},
		{[]string{"proxy", "--teamup-bin", "relative", "--codex-bin", "/bin/codex", "--driver-socket", "/tmp/driver.sock", "--adapter-version", "0.154.0"}, nil, 1},
		{[]string{"proxy", "--teamup-bin", "/bin/teamup", "--codex-bin", "/bin/codex", "--driver-socket", "/tmp/driver.sock", "--adapter-version", "0.154.0"}, nil, 1},
		{[]string{"proxy", "--teamup-bin", "/bin/teamup", "--codex-bin", "/bin/codex", "--driver-socket", "/tmp/driver.sock", "--adapter-version", "0.999.0"}, nil, 2},
	} {
		var stderr bytes.Buffer
		getenv := func(key string) string { return test.env[key] }
		code := run(context.Background(), test.args, strings.NewReader(""), &bytes.Buffer{}, &stderr, getenv, func() (string, error) { return "/tmp", nil }, func(context.Context) error { return errors.New("fixture") })
		if code != test.code || stderr.Len() == 0 {
			t.Fatalf("args=%v code=%d stderr=%q", test.args, code, stderr.String())
		}
	}
}

func TestServiceModeDelegatesWithoutProxyArguments(t *testing.T) {
	called := false
	code := run(context.Background(), nil, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, os.Getenv, os.Getwd, func(context.Context) error {
		called = true
		return nil
	})
	if code != 0 || !called {
		t.Fatalf("code=%d called=%v", code, called)
	}
}

func TestServiceModeReportsStartupFailure(t *testing.T) {
	var stderr bytes.Buffer
	code := run(context.Background(), nil, strings.NewReader(""), &bytes.Buffer{}, &stderr, os.Getenv, os.Getwd, func(context.Context) error {
		return errors.New("publish initial service health: invalid publication")
	})
	if code != 1 || !strings.Contains(stderr.String(), "publish initial service health: invalid publication") {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}
}

func TestReferenceModeEmitsOnlyRedactedNativeReference(t *testing.T) {
	const nativeID = "00000000-0000-7000-8000-000000000042"
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"reference", "codex", nativeID}, strings.NewReader(""), &stdout, &stderr, nil, nil, nil)
	if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(strings.TrimSpace(stdout.String()), "sha256:") || strings.Contains(stdout.String(), nativeID) {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"reference", "codex", "private-invalid-id"}, strings.NewReader(""), &stdout, &stderr, nil, nil, nil)
	if code != 2 || stdout.Len() != 0 || strings.Contains(stderr.String(), "private-invalid-id") {
		t.Fatalf("invalid code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	const copilotID = "11111111-1111-4111-8111-111111111111"
	code = run(context.Background(), []string{"reference", "copilot", copilotID}, strings.NewReader(""), &stdout, &stderr, nil, nil, nil)
	if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(strings.TrimSpace(stdout.String()), "sha256:") || strings.Contains(stdout.String(), copilotID) {
		t.Fatalf("Copilot code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	const cursorID = "22222222-2222-4222-8222-222222222222"
	code = run(context.Background(), []string{"reference", "cursor", cursorID}, strings.NewReader(""), &stdout, &stderr, nil, nil, nil)
	if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(strings.TrimSpace(stdout.String()), "sha256:") || strings.Contains(stdout.String(), cursorID) {
		t.Fatalf("Cursor code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	const openCodeID = "ses_0123456789abcdefghijklmnop"
	code = run(context.Background(), []string{"reference", "opencode", openCodeID}, strings.NewReader(""), &stdout, &stderr, nil, nil, nil)
	if code != 0 || stderr.Len() != 0 || !strings.HasPrefix(strings.TrimSpace(stdout.String()), "sha256:") || strings.Contains(stdout.String(), openCodeID) {
		t.Fatalf("OpenCode code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestEnsureStateDirectoryCreatesOnlyPrivateLeaf(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "private")
	if err := ensureStateDirectory(filepath.Join(parent, "state.sqlite3")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(parent)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("state directory=%v err=%v", info, err)
	}
}

func TestCodexAttachExecutesExactPrivateRouteWithoutPrintingIt(t *testing.T) {
	const (
		configPath = "/private/project/session-manager.json"
		bindingID  = "bnd_000102030405060708090a0b0c0d0e0f"
		binary     = "/opt/codex"
		socket     = "/private/runtime/app.sock"
		workspace  = "/private/project"
	)
	var loadedConfig, loadedBinding, changedDirectory, executedPath string
	var executedArgs []string
	loader := func(config, binding string) (codex.AttachDescriptor, error) {
		loadedConfig, loadedBinding = config, binding
		return codex.AttachDescriptor{CodexBinary: binary, SocketPath: socket, Workspace: workspace}, nil
	}
	chdir := func(path string) error { changedDirectory = path; return nil }
	execute := func(path string, args, _ []string) error {
		executedPath, executedArgs = path, append([]string(nil), args...)
		return nil
	}
	var stderr bytes.Buffer
	code := runCodexAttach([]string{"attach", "--config", configPath, "--binding", bindingID}, &stderr, loader, chdir, execute)
	if code != 0 || stderr.Len() != 0 || loadedConfig != configPath || loadedBinding != bindingID || changedDirectory != workspace ||
		executedPath != binary || strings.Join(executedArgs, " ") != binary+" --remote unix://"+socket {
		t.Fatalf("code=%d stderr=%q load=%q/%q cwd=%q exec=%q %#v", code, stderr.String(), loadedConfig, loadedBinding, changedDirectory, executedPath, executedArgs)
	}
}

func TestCodexAttachFailsClosedWithoutLeakingDescriptorDetails(t *testing.T) {
	secret := "/private/runtime/secret-app.sock"
	loader := func(string, string) (codex.AttachDescriptor, error) {
		return codex.AttachDescriptor{}, errors.New(secret)
	}
	var stderr bytes.Buffer
	code := runCodexAttach([]string{"attach", "--config", "/config", "--binding", "bnd_000102030405060708090a0b0c0d0e0f"}, &stderr, loader, os.Chdir, func(string, []string, []string) error { return nil })
	if code != 1 || stderr.Len() == 0 || strings.Contains(stderr.String(), secret) {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}
	stderr.Reset()
	if code = runCodexAttach([]string{"attach"}, &stderr, loader, os.Chdir, nil); code != 2 || !strings.Contains(stderr.String(), "usage:") {
		t.Fatalf("invalid args code=%d stderr=%q", code, stderr.String())
	}
}
