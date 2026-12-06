package claude

import (
	"errors"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/localruntime"
)

func expectNativeExit(t *testing.T, pid int) {
	t.Helper()
	if _, err := localruntime.ProcessStartTicks(pid); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("native process %d survived the failed stream: %v", pid, err)
	}
}
