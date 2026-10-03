package cursoracp

import (
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/copilotacp"
)

func TestControllerProcessID(t *testing.T) {
	for _, controller := range []*Controller{nil, {}, {inner: &copilotacp.Controller{}}} {
		if pid := controller.ProcessID(); pid != 0 {
			t.Fatalf("unlaunched process identity=%d, want zero", pid)
		}
	}
}
