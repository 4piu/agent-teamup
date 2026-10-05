package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// hostEnvironment is the developer's environment after host-harness scrubbing,
// captured before any runtime harness replaces HOME and XDG with t.Setenv. A
// live test's Claude needs this HOME to find its credentials.
var hostEnvironment []string

var testManager struct {
	once      sync.Once
	directory string
	path      string
	output    []byte
	err       error
}

// testTeamupManager builds the real project-aware manager once per package
// run. It lives outside any one test's TempDir because several tests share
// it; TestMain removes it after the run.
func testTeamupManager(t *testing.T) string {
	t.Helper()
	testManager.once.Do(func() {
		testManager.directory, testManager.err = os.MkdirTemp("", "teamup-test-manager-")
		if testManager.err != nil {
			return
		}
		testManager.path = filepath.Join(testManager.directory, "teamup")
		build := exec.Command("go", "build", "-o", testManager.path, "../teamup")
		testManager.output, testManager.err = build.CombinedOutput()
	})
	if testManager.err != nil {
		t.Fatalf("build test Teamup manager: %v\n%s", testManager.err, testManager.output)
	}
	return testManager.path
}

func removeTestTeamupManager() {
	if testManager.directory != "" {
		_ = os.RemoveAll(testManager.directory)
	}
}
