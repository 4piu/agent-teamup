package codex

import (
	"os"
	"testing"
)

func TestMain(testingMain *testing.M) {
	code := testingMain.Run()
	if fixtureBuild.dir != "" {
		_ = os.RemoveAll(fixtureBuild.dir)
	}
	os.Exit(code)
}
