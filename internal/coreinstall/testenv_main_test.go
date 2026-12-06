package coreinstall

import (
	"os"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	if ready := os.Getenv("TEAMUP_TEST_STALE_CONNECTOR_READY"); ready != "" {
		if err := os.WriteFile(ready, nil, 0600); err != nil {
			panic(err)
		}
		time.Sleep(20 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}
