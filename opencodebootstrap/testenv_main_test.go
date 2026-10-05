package opencodebootstrap

import (
	"os"
	"testing"

	"github.com/4piu/agent-teamup/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	os.Exit(m.Run())
}
