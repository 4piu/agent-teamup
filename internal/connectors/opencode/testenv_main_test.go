package opencode

import (
	"context"
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	// Unit fixtures have no project on disk; results use the default budget.
	opencodeProjectSettings = func(context.Context, string) (settings.Settings, error) { return settings.Defaults(), nil }
	os.Exit(m.Run())
}
