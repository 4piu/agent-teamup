//go:build linux

package webui

import (
	"bufio"
	"errors"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A second server for the project refuses before binding, at the same or
// another address; a port held by anything else stays a bind error.
func TestSecondServerRefusesAndForeignPortIsBindError(t *testing.T) {
	fixture := newCoreFixture(t)
	bootstrap := testBootstrap(t, fixture.socketPath)
	first := startTestLauncherFor(t, bootstrap, Options{Listen: "127.0.0.1:0"})
	for _, listen := range []string{"", first.instance.listen} {
		second, err := newLauncher(bootstrap, Options{Listen: listen})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := second.start(); !errors.Is(err, errServerRunning) {
			t.Fatalf("second server at %q = %v", listen, err)
		}
		if second.listener != nil {
			t.Fatal("a refused server bound a listener")
		}
	}

	foreign, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Close()
	other := testBootstrap(t, fixture.socketPath)
	blocked, err := newLauncher(other, Options{Listen: foreign.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blocked.start(); err == nil || errors.Is(err, errServerRunning) || !strings.Contains(err.Error(), "listen on") {
		t.Fatalf("foreign port = %v", err)
	}
	release, err := acquireServerLock(*other.ConfigPath)
	if err != nil {
		t.Fatalf("lock after bind failure: %v", err)
	}
	release()
	release()
}

// A crashed server's lock is released by process exit.
func TestCrashReleasesServerLock(t *testing.T) {
	if directory := os.Getenv("TEAMUP_WEBUI_LOCK_HELPER"); directory != "" {
		if _, err := acquireServerLock(directory); err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.WriteString("locked\n")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		os.Exit(3)
	}
	directory := t.TempDir()
	helper := exec.Command(os.Args[0], "-test.run=^TestCrashReleasesServerLock$")
	helper.Env = append(os.Environ(), "TEAMUP_WEBUI_LOCK_HELPER="+directory)
	stdin, err := helper.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		_ = helper.Process.Kill()
		t.Fatalf("helper = %q, %v", line, err)
	}
	if _, err := acquireServerLock(directory); !errors.Is(err, errServerRunning) {
		_ = helper.Process.Kill()
		t.Fatalf("lock while helper holds it = %v", err)
	}
	_ = helper.Process.Kill()
	_ = helper.Wait()
	_ = stdin.Close()
	release, err := acquireServerLock(directory)
	if err != nil {
		t.Fatalf("lock after crash = %v", err)
	}
	release()
}
