//go:build acceptance && linux

package at188

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestMissingRequiredLifecycleNeverInventsOnDemand(t *testing.T) {
	r := newRoom(t)
	r.must("server", "on-demand", "off")
	r.must("server", "down")
	original, err := os.ReadFile(r.configPath())
	if err != nil {
		t.Fatal(err)
	}
	// Restore before the room's owned-process cleanup, including on failure.
	t.Cleanup(func() { writeFixture(t, r.configPath(), original, 0600) })
	writeFixture(t, r.configPath(), []byte(`{"format_version":1}`), 0600)
	info, err := os.Stat(r.configPath())
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("FIXTURE: required-key case needs a readable mode-0600 file: %v %v", info, err)
	}
	capture := func(args ...string) (string, string, error) {
		t.Helper()
		cmd := r.command(args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		t.Logf("required-key command=%q stdout=%q stderr=%q error=%v", args, stdout.String(), stderr.String(), err)
		return stdout.String(), stderr.String(), err
	}
	// f674's strict decoder requires on_demand in an existing file. Only a
	// missing FILE defaults; optional omissions and explicit null are not this case.
	const configError = "invalid project config version or fields"
	for _, command := range []struct {
		args      []string
		operation string
	}{
		{[]string{"server", "status", "--json"}, "server status"},
		{[]string{"server", "status"}, "server status"},
		{[]string{"server", "ensure", "--json"}, "ensure server"},
		{[]string{"server", "ensure"}, "ensure server"},
	} {
		stdout, stderr, err := capture(command.args...)
		var exit *exec.ExitError
		want := "teamup: " + command.operation + ": " + configError + "\n"
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || stdout != "" || stderr != want {
			t.Errorf("MISSING_REQUIRED_LIFECYCLE_INVENTED_VALUE: absent-server %q must retain original required-key error/exit: stdout=%q stderr=%q error=%v", command.args, stdout, stderr, err)
		}
	}
	stdout, _, err := capture("settings", "--json")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("invalid saved settings must fail visibly: %v %s", err, stdout)
	}
	var shown inspection
	decode(t, stdout, &shown)
	if shown.Server != "not_running" || shown.Effective != nil || shown.RestartNeeded != nil || shown.Saved.State != "invalid" || shown.Saved.Revision != nil || shown.Saved.RoomValues != nil || shown.Saved.Error == nil || *shown.Saved.Error != configError {
		t.Errorf("missing required key must remain canonical invalid saved state without an effective snapshot: %+v", shown)
	}
	if value, present := shown.Saved.Lifecycle["on_demand"]; !present || value != nil {
		t.Errorf("MISSING_REQUIRED_SAVED_VALUE: undecodable required on_demand must be explicitly null, not a default: %+v", shown.Saved.Lifecycle)
	}
}
