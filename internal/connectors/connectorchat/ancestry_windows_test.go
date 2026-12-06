package connectorchat

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

func TestWindowsBridgeRecognizesOnlyTheLauncherHop(t *testing.T) {
	const parentEnv = "TEAMUP_TEST_BRIDGE_PARENT"
	const launchEnv = "TEAMUP_TEST_BRIDGE_LAUNCH"
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if marker := os.Getenv(launchEnv); marker == "grandchild" {
		appPID, err := strconv.Atoi(os.Getenv(parentEnv))
		if err != nil {
			t.Fatal(err)
		}
		parent, ok := connectorParentIdentity()
		if !ok || !BridgeParentMatches(parent.pid) {
			t.Fatal("direct bridge parent was refused")
		}
		if expected := os.Getenv("TEAMUP_MANAGER_EXECUTABLE") != ""; BridgeParentMatches(appPID) != expected {
			t.Fatalf("application grandparent %d: expected recognition %t", appPID, expected)
		}
		return
	} else if marker != "" {
		child := exec.CommandContext(t.Context(), marker, "-test.run=^TestWindowsBridgeRecognizesOnlyTheLauncherHop$")
		child.Env = append(os.Environ(), launchEnv+"=grandchild")
		if out, err := child.CombinedOutput(); err != nil {
			t.Fatalf("bridge child: %s, %v", out, err)
		}
		return
	}
	dir := t.TempDir()
	launcher := filepath.Join(dir, "teamup.exe")
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher, data, 0700); err != nil {
		t.Fatal(err)
	}
	sameFile := filepath.Join(dir, "same-image.exe")
	if err := os.Link(launcher, sameFile); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{launcher, sameFile, ""} {
		cmd := exec.CommandContext(t.Context(), launcher, "-test.run=^TestWindowsBridgeRecognizesOnlyTheLauncherHop$")
		cmd.Env = append(os.Environ(), launchEnv+"="+self, fmt.Sprintf("%s=%d", parentEnv, os.Getpid()), "TEAMUP_MANAGER_EXECUTABLE="+env)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("launcher hop (%q): %s, %v", env, out, err)
		}
	}
}
