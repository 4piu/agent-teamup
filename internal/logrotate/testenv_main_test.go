package logrotate

import (
	"github.com/4piu/agent-teamup/testenv"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	os.Exit(m.Run())
}
