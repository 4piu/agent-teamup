package manager

import (
	"os"
	"testing"

	"github.com/4piu/agent-teamup/testenv"
)

func TestMain(m *testing.M) {
	if report := os.Getenv(bootstrapProbeReportEnv); report != "" {
		os.Exit(runBootstrapProbe(report))
	}
	testenv.ScrubHostHarness()
	os.Exit(m.Run())
}
