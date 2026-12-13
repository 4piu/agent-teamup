//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestDeclinedAgentManagerDisableLeavesTurnOnPending(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping launcher and core builds")
	}
	root := t.TempDir()
	room := filepath.Join(root, "room")
	if err := os.Mkdir(room, 0o700); err != nil {
		t.Fatal(err)
	}
	launcher, core := filepath.Join(root, "teamup"), filepath.Join(root, "core")
	buildVersioned(t, "./cmd/teamup", launcher, "dev")
	buildVersioned(t, "./cmd/teamup-core", core, "0.2.0")
	run := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, launcher, args...)
		command.Dir = room
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("teamup %v: %v\n%s", args, err, output)
		}
		return string(output)
	}
	run("init", ".")
	run("install", core)
	t.Cleanup(func() { run("stop", "--force") })
	const id = "teamup.session-manager"
	run("install", makeTurnOnFixture(t, root, id))
	run("config", "set", "on_demand", "true")
	before, err := toolchain.PendingTurnOns(room)
	if _, has := before[id]; err != nil || !has {
		t.Fatalf("expected a pending turn-on before the prompt: %v, %v", before, err)
	}

	answerDisable := func(answer string) ([]byte, error) {
		t.Helper()
		master, terminal, err := openLinuxPTY()
		if err != nil {
			t.Fatal(err)
		}
		defer master.Close()
		defer terminal.Close()
		if _, err := master.WriteString(answer + "\n"); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, launcher, "plugin", "disable", id)
		command.Dir, command.Stdin = room, terminal
		return command.CombinedOutput()
	}
	output, err := answerDisable("n")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 || strings.Count(string(output), "Continue? [y/N]") != 1 {
		t.Fatalf("declined disable: %v\n%s", err, output)
	}
	if _, state, err := runtimecore.InspectPassive(t.Context(), room); err != nil || state != runtimecore.PassiveServerAbsent {
		t.Fatalf("declined disable reached the room: state=%v, error=%v", state, err)
	}
	if after, err := toolchain.PendingTurnOns(room); err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("declined disable changed pending turn-ons: %v, %v", after, err)
	}

	output, err = answerDisable("y")
	if err != nil || strings.Count(string(output), "Continue? [y/N]") != 1 {
		t.Fatalf("confirmed disable: %v\n%s", err, output)
	}
	if after, err := toolchain.PendingTurnOns(room); err != nil || len(after) != 0 {
		t.Fatalf("confirmed disable did not consume the pending turn-on: %v, %v", after, err)
	}
	if status := run("plugin", "status", id); !strings.Contains(status, "State: Disabled") {
		t.Fatalf("the core did not disable the manager:\n%s", status)
	}
}
