package webui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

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
	directory := t.TempDir()
	release, err := acquireServerLock(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	second, err := acquireServerLock(directory)
	if !errors.Is(err, errServerRunning) {
		if second != nil {
			second()
		}
		t.Fatalf("second lock = %v, want %v", err, errServerRunning)
	}
	release()
	again, err := acquireServerLock(directory)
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
	directory := t.TempDir()
	release, err := lockDirectory(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	try, err := lockWebUIFile(filepath.Join(directory, configLockFile), windows.LOCKFILE_FAIL_IMMEDIATELY)
	if try != nil {
		try()
	}
	if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		t.Fatalf("config contender: got %v, want lock violation", err)
	}
	acquired := make(chan error, 1)
	go func() {
		second, err := lockDirectory(directory)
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
