package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const testLockProjectID = "prj_00000000000000000000000000"

func TestMain(m *testing.M) {
	local, err := os.MkdirTemp("", "webui-local-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := 1
	if err := os.Setenv("LOCALAPPDATA", local); err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = m.Run()
	}
	if err := os.RemoveAll(local); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	os.Exit(code)
}

func prepareTestProjectLocks(t *testing.T, projectID string) {
	t.Helper()
	directory := filepath.Join(os.Getenv("LOCALAPPDATA"), "Teamup", "locks", projectID)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
}

func prepareTestProject(t *testing.T, root, projectID string) {
	t.Helper()
	prepareTestProjectLocks(t, projectID)
	state := filepath.Join(root, ".teamup")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	binding := fmt.Sprintf(`{"format_version":1,"project_id":%q}`, projectID)
	if err := os.WriteFile(filepath.Join(state, "project.json"), []byte(binding), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsLauncherRefusesStaleBinding(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		binding string
		reason  string
	}{
		{name: "removed"},
		{name: "replaced", binding: `{"format_version":1,"project_id":"prj_00000000000000000000000004"}`},
		{name: "duplicate key", binding: fmt.Sprintf(`{"format_version":1,"project_id":"prj_00000000000000000000000004","project_id":%q}`, testLockProjectID), reason: "duplicate binding field"},
		{name: "mis-cased key", binding: fmt.Sprintf(`{"FORMAT_VERSION":1,"project_id":%q}`, testLockProjectID), reason: "unknown binding field"},
		{name: "unknown key", binding: fmt.Sprintf(`{"format_version":1,"project_id":%q,"extra":true}`, testLockProjectID), reason: "unknown binding field"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			bootstrap := testBootstrap(t, "unused")
			state := filepath.Join(bootstrap.ProjectRoot, ".teamup")
			if scenario.binding == "" {
				if err := os.RemoveAll(state); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(filepath.Join(state, "project.json"), []byte(scenario.binding), 0o600); err != nil {
				t.Fatal(err)
			}
			instance, err := newLauncher(bootstrap, Options{Listen: "127.0.0.1:0"})
			if err != nil {
				t.Fatal(err)
			}
			done, err := instance.start(instance.bind)
			if done != nil {
				_ = instance.shutdown()
			}
			if err == nil || !strings.Contains(err.Error(), "project binding") || !strings.Contains(err.Error(), scenario.reason) {
				t.Fatalf("stale launcher startup = %v", err)
			}
			if _, err := os.Stat(*bootstrap.ConfigPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stale launcher created config state: %v", err)
			}
			if scenario.binding == "" {
				if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("stale launcher recreated .teamup: %v", err)
				}
			}
			release, err := acquireServerLock(*bootstrap.ConfigPath, bootstrap.ProjectID)
			if err != nil {
				t.Fatalf("stale launcher kept the server lock: %v", err)
			}
			release()
		})
	}
}

func TestWindowsProjectLockDirectory(t *testing.T) {
	if base := os.Getenv("TEAMUP_TEST_LOCK_BASE"); base != "" {
		t.Setenv("LOCALAPPDATA", base)
	}
	got, err := projectLockDirectory(testLockProjectID)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(os.Getenv("LOCALAPPDATA"), "Teamup", "locks", testLockProjectID)
	if got != want {
		t.Fatalf("project lock directory = %q, want %q", got, want)
	}
	if root := os.Getenv("TEAMUP_TEST_CORE_LOCK_DIRECTORY"); root != "" && got != root {
		t.Fatal("the root and Web UI derived different project lock directories")
	}
}

func TestWindowsCoreEndpoint(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	const project = "prj_00000000000000000000000000"
	const otherProject = "prj_00000000000000000000000004"
	prefix := `\\.\pipe\teamup-v1-`
	expected := prefix + user.User.Sid.String() + "-" + project
	if root := os.Getenv("TEAMUP_TEST_CORE_ENDPOINT"); root != "" && root != expected {
		t.Fatal("the root and Web UI derived different endpoints")
	}
	if !validCoreEndpoint(project, expected) {
		t.Fatal("refused the current account's project endpoint")
	}
	for _, address := range []string{
		prefix + "S-1-0-0-" + project,
		prefix + user.User.Sid.String() + "-" + otherProject,
	} {
		if validCoreEndpoint(project, address) {
			t.Fatalf("accepted another account or project's endpoint %q", address)
		}
	}
}

func TestWindowsServerLockRefusesSecondHolder(t *testing.T) {
	prepareTestProjectLocks(t, testLockProjectID)
	directory := t.TempDir()
	release, err := acquireServerLock(directory, testLockProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	lockPath, err := projectLockDirectory(testLockProjectID)
	if err != nil {
		t.Fatal(err)
	}
	coreFile, err := os.OpenFile(filepath.Join(lockPath, serverLockFile), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer coreFile.Close()
	// Reproduce the root's LockFileEx range independently of the plugin helper.
	coreOffset := windows.Overlapped{OffsetHigh: 0x7fffffff}
	coreHandle := windows.Handle(coreFile.Fd())
	err = windows.LockFileEx(coreHandle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &coreOffset)
	if err == nil {
		_ = windows.UnlockFileEx(coreHandle, 0, 1, 0, &coreOffset)
	}
	if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		t.Errorf("core lock contender = %v, want lock violation", err)
	}
	second, err := acquireServerLock(directory, testLockProjectID)
	if !errors.Is(err, errServerRunning) {
		if second != nil {
			second()
		}
		t.Fatalf("second lock = %v, want %v", err, errServerRunning)
	}
	release()
	again, err := acquireServerLock(directory, testLockProjectID)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	again()
}

func TestWindowsCorePeerAndRefusal(t *testing.T) {
	path := testCoreSocketPath(t)
	listener, err := listenTestCore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	connected := make(chan error, 1)
	go func() {
		for i := 0; i < 2; i++ {
			peer, err := listener.Accept()
			if err != nil {
				connected <- err
				return
			}
			_ = peer.SetReadDeadline(time.Now().Add(time.Second))
			n, err := peer.Read(make([]byte, 1))
			_ = peer.Close()
			if n != 0 || !errors.Is(err, io.EOF) {
				connected <- errors.New("peer did not close without sending data")
				return
			}
		}
		connected <- nil
	}()
	connection, err := dialVerifiedCore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	_ = connection.Close()

	fakeSID, err := windows.StringToSid("S-1-0-0")
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := dialCoreWithPeerSID(ctx, path, func(windows.Handle) (*windows.SID, error) {
		return fakeSID, nil
	})
	if wrong != nil {
		wrong.Close()
		t.Fatal("unverified connection was returned")
	}
	if err == nil || !strings.Contains(err.Error(), "SID does not match") {
		t.Fatalf("fake server SID: got %v", err)
	}
	select {
	case err := <-connected:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestWindowsConfigLockWaitsForHolder(t *testing.T) {
	prepareTestProjectLocks(t, testLockProjectID)
	directory := t.TempDir()
	release, err := lockDirectory(directory, testLockProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	try, err := lockProjectFile(testLockProjectID, configLockFile, windows.LOCKFILE_FAIL_IMMEDIATELY)
	if try != nil {
		try()
	}
	if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		t.Fatalf("config contender: got %v, want lock violation", err)
	}
	acquired := make(chan error, 1)
	go func() {
		second, err := lockDirectory(directory, testLockProjectID)
		if second != nil {
			second()
		}
		acquired <- err
	}()
	select {
	case err := <-acquired:
		t.Fatalf("config contender returned before release: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	release()
	select {
	case err := <-acquired:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("config lock stayed held after release")
	}
}

func TestWindowsReadInheritedClientBootstrap(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const projectID = "prj_00000000000000000000000000"
	config := filepath.Join(root, ".teamup", "data", "plugins", webUIPluginID)
	want := ClientBootstrap{
		ProtocolVersion: supportedProtocolVersion, ProjectID: projectID,
		ProjectRoot: root, ConfigPath: &config, DataPath: config,
		SocketPath: coreEndpoint(projectID), PluginID: webUIPluginID,
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if err := json.NewEncoder(writer).Encode(want); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	var inherited windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(reader.Fd()),
		windows.CurrentProcess(), &inherited, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	t.Setenv(clientBootstrapEnvironment, strconv.FormatUint(uint64(inherited), 10))
	got, err := ReadInheritedClientBootstrap()
	if err != nil {
		t.Fatal(err)
	}
	if got.ProjectID != projectID || got.SocketPath != want.SocketPath {
		t.Fatalf("bootstrap = %+v", got)
	}
	if _, present := os.LookupEnv(clientBootstrapEnvironment); present {
		t.Fatal("client bootstrap marker was retained")
	}
}

func TestWindowsWebUILocksAllowStateStaging(t *testing.T) {
	prepareTestProjectLocks(t, testLockProjectID)
	for _, lock := range []struct {
		name    string
		acquire func(string, string) (func(), error)
	}{
		{"server", acquireServerLock},
		{"config", lockDirectory},
	} {
		t.Run(lock.name, func(t *testing.T) {
			room := t.TempDir()
			state := filepath.Join(room, ".teamup")
			config := filepath.Join(state, "data", "plugins", webUIPluginID)
			if err := os.MkdirAll(config, 0o700); err != nil {
				t.Fatal(err)
			}
			release, err := lock.acquire(config, testLockProjectID)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if err := os.Rename(state, filepath.Join(room, ".teamup.destroying-test")); err != nil {
				t.Fatalf("stage .teamup while holding the Web UI %s lock: %v", lock.name, err)
			}
		})
	}
}
