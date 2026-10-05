package codex

import (
	"os"
	"testing"

	"github.com/4piu/agent-teamup/internal/testenv"
)

func TestMain(testingMain *testing.M) {
	testenv.ScrubHostHarness()
	code := testingMain.Run()
	if fixtureBuild.dir != "" {
		_ = os.RemoveAll(fixtureBuild.dir)
	}
	os.Exit(code)
}
