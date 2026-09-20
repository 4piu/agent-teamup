package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/buildinfo"
)

func TestExecutableBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping executable build in short mode")
	}

	binary := filepath.Join(t.TempDir(), "teamup")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}

	build := exec.Command("go", "build", "-o", binary, ".")
	build.Dir = "."
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build executable: %v\n%s", err, output)
	}

	version := exec.Command(binary, "version", "--json")
	version.Env = append(os.Environ(), "TEAMUP_ENABLE_TEST_COMMANDS=")
	output, err := version.Output()
	if err != nil {
		t.Fatalf("teamup version --json: %v", err)
	}
	var info buildinfo.Info
	if err := json.Unmarshal(output, &info); err != nil {
		t.Fatalf("decode version output: %v; output=%q", err, output)
	}
	if info.Name != "teamup" || info.Version == "" {
		t.Fatalf("unexpected version document: %#v", info)
	}

	disabled := exec.Command(binary, "__test", "echo", "hidden")
	disabled.Env = append(os.Environ(), "TEAMUP_ENABLE_TEST_COMMANDS=")
	disabledOutput, err := disabled.CombinedOutput()
	if err == nil {
		t.Fatal("hidden command succeeded without opt-in")
	}
	var exitErr *exec.ExitError
	if !strings.Contains(string(disabledOutput), "unknown command") ||
		!errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("hidden command: err=%v output=%q", err, disabledOutput)
	}

	enabled := exec.Command(binary, "__test", "echo", "black-box")
	enabled.Env = append(os.Environ(), "TEAMUP_ENABLE_TEST_COMMANDS=1")
	enabledOutput, err := enabled.Output()
	if err != nil {
		t.Fatalf("enabled test command: %v", err)
	}
	if string(enabledOutput) != "black-box\n" {
		t.Fatalf("enabled output = %q", enabledOutput)
	}
}
