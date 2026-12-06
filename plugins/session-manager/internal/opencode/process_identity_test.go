//go:build !windows

// The fixture uses /bin/sh and prints the Unix shell PID.

package opencode

import (
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

func TestControllerProcessID(t *testing.T) {
	command := nativeprocess.NewCommand("/bin/sh", "-c", "echo $$")
	controller := &Controller{cmd: command}
	for _, unstarted := range []*Controller{nil, {}, controller} {
		if pid := unstarted.ProcessID(); pid != 0 {
			t.Fatalf("unlaunched process identity=%d, want zero", pid)
		}
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(stdout)
	if err := command.Wait(); err != nil {
		t.Fatal(err)
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
	want, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || want < 1 || controller.ProcessID() != want {
		t.Fatalf("native process identity=%d, announced app pid=%q (%v)", controller.ProcessID(), data, err)
	}
}
