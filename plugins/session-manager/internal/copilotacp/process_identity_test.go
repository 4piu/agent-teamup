package copilotacp

import (
	"os"
	"os/exec"
	"testing"
)

func TestControllerProcessID(t *testing.T) {
	for _, controller := range []*Controller{nil, {}, {cmd: &exec.Cmd{}}} {
		if pid := controller.ProcessID(); pid != 0 {
			t.Fatalf("unlaunched process identity=%d, want zero", pid)
		}
	}
	controller := &Controller{cmd: &exec.Cmd{Process: &os.Process{Pid: 4242}}}
	if pid := controller.ProcessID(); pid != 4242 {
		t.Fatalf("native process identity=%d, want 4242", pid)
	}
}
