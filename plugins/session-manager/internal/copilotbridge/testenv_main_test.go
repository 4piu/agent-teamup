package copilotbridge

import (
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	os.Exit(m.Run())
}
