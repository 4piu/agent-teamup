//go:build acceptance && linux

package at188

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestUnreadableLifecycleNeverInventsOnDemand(t *testing.T) {
	r := newRoom(t)
	r.must("config", "set", "on_demand", "false")
	r.must("server", "down")
	if os.Geteuid() == 0 {
		t.Fatal("FIXTURE: unreadable-file case requires the ordinary non-root test UID")
	}
	t.Cleanup(func() { _ = os.Chmod(r.configPath(), 0600) })
	setUnreadable := func() {
		t.Helper()
		if err := os.Chmod(r.configPath(), 0000); err != nil {
			t.Fatal(err)
		}
	}
	setReadable := func() {
		t.Helper()
		if err := os.Chmod(r.configPath(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	capture := func(args ...string) (string, string, error) {
		t.Helper()
		cmd := r.command(args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		t.Logf("lifecycle command=%q stdout=%q stderr=%q error=%v", args, stdout.String(), stderr.String(), err)
		return stdout.String(), stderr.String(), err
	}
	// P2 D3: a file problem is reported as "<file>: <key>: <reason>"; the
	// exact reason text belongs to the product, the named file does not.
	const readError = "settings.json: "
	checkSavedTruth := func() {
		t.Helper()
		out, errText, err := capture("config", "show", "--json")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("unreadable configuration inspection must fail visibly: %v %s", err, out)
		}
		if out != "" || !strings.Contains(errText, readError) {
			t.Fatalf("unreadable saved inspection invented values or hid the file: stdout=%q stderr=%q", out, errText)
		}
	}

	setUnreadable()
	checkSavedTruth()
	// Baseline f674 commandError wording/exit is preserved, not replaced with
	// a concrete lifecycle value, successful status, or fabricated JSON.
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
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || stdout != "" || !strings.Contains(stderr, readError) {
			t.Fatalf("UNREADABLE_LIFECYCLE_INVENTED_VALUE: absent-server %q must retain original read error/exit, not successful/default status: stdout=%q stderr=%q error=%v", command.args, stdout, stderr, err)
		}
	}
	checkSavedTruth()

	setReadable()
	r.must("server", "up", "-d")
	setUnreadable()
	stdout, stderr, err := capture("server", "down")
	if err != nil || !strings.Contains(stdout, "State: not_running") || strings.Contains(strings.ToLower(stdout), "on-demand") || strings.Contains(strings.ToLower(stdout), "next teamup use") || !strings.Contains(stdout+stderr, readError) {
		t.Fatalf("running Stop must succeed, warn with the existing read error and omit invented lifecycle/footer: stdout=%q stderr=%q error=%v", stdout, stderr, err)
	}
	checkSavedTruth()
	setReadable()
	var stopped struct {
		State    string
		PID      int
		OnDemand bool `json:"on_demand"`
	}
	decode(t, r.must("server", "status", "--json"), &stopped)
	if stopped.State != "not_running" || stopped.PID != 0 || stopped.OnDemand {
		t.Fatalf("Stop did not actually stop the room/preserve the saved false value: %+v", stopped)
	}
}
