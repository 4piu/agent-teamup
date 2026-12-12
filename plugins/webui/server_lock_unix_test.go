//go:build linux || darwin

package webui

import (
	"errors"
	"net"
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
		if _, err := second.start(second.bind); !errors.Is(err, errServerRunning) {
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
	if _, err := blocked.start(blocked.bind); err == nil || errors.Is(err, errServerRunning) || !strings.Contains(err.Error(), "listen on") {
		t.Fatalf("foreign port = %v", err)
	}
	release, err := acquireServerLock(*other.ConfigPath, other.ProjectID)
	if err != nil {
		t.Fatalf("lock after bind failure: %v", err)
	}
	release()
	release()
}
