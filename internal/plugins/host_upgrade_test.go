package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// writeHostBundle copies the fixture service's bundle as another version,
// letting change edit its manifest, and returns the new manifest path. The
// copy runs the same script with the same recorded paths.
func writeHostBundle(t *testing.T, fixture *projectRepositoryFixture, version string, change func(map[string]any)) string {
	t.Helper()
	directory := testManagedBundleDirectory(fixture.registry.root, projectRepositoryPluginID, version)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(filepath.Join(filepath.Dir(fixture.manifest), "fixture-service"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "fixture-service"), script, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(fixture.manifest)
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	document["plugin_version"] = version
	if change != nil {
		change(document)
	}
	data, err = json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(directory, "manifest.json")
	if err := os.WriteFile(manifest, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func pluginStatus(t *testing.T, host *Host) PluginStatus {
	t.Helper()
	status, err := host.Status(context.Background(), projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	return status
}

// A requested Restart or Enable applies the bundle selected when it is
// admitted; a redundant Enable of a running service changes nothing.
func TestHostRequestedLaunchAppliesSelectedBundle(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	first, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil || first.Version != "1.0.0" || first.ManifestPath != fixture.manifest {
		t.Fatalf("first generation = %#v, %v", first, err)
	}
	second := writeHostBundle(t, fixture, "2.0.0", nil)
	selectTestBundle(t, fixture.registry, second)
	if status := pluginStatus(t, host); status.ObservedVersion != "2.0.0" || status.PinnedVersion != "1.0.0" ||
		status.RunningVersion != "1.0.0" || !status.RestartNeeded {
		t.Fatalf("pending update status = %#v", status)
	}
	enabled, err := host.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{ExpectedRevision: 1})
	if err != nil || enabled.Changed || host.RuntimeStatus(projectRepositoryPluginID).Generation != first.Generation {
		t.Fatalf("redundant enable changed the running generation: %#v, %v", enabled, err)
	}
	restarted, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil || restarted.Version != "2.0.0" || restarted.ManifestPath != second || restarted.Generation <= first.Generation {
		t.Fatalf("restart did not apply the selected bundle: %#v, %v", restarted, err)
	}
	if status := pluginStatus(t, host); status.PinnedVersion != "2.0.0" || status.RunningVersion != "2.0.0" || status.RestartNeeded {
		t.Fatalf("status after applying the update = %#v", status)
	}

	disabled, err := host.Disable(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	third := writeHostBundle(t, fixture, "3.0.0", nil)
	selectTestBundle(t, fixture.registry, third)
	if status := pluginStatus(t, host); status.PinnedVersion != "2.0.0" || status.RunningVersion != "" || !status.RestartNeeded {
		t.Fatalf("disabled status = %#v", status)
	}
	if _, err := host.Enable(context.Background(), fixture.actor, projectRepositoryPluginID,
		EnableRequest{ExpectedRevision: disabled.Enablement.Revision}); err != nil {
		t.Fatal(err)
	}
	if current := host.RuntimeStatus(projectRepositoryPluginID); current.Version != "3.0.0" || current.ManifestPath != third {
		t.Fatalf("enable did not apply the selected bundle: %#v", current)
	}
	if _, err := host.Stop(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	if status := pluginStatus(t, host); status.PinnedVersion != "3.0.0" || status.RunningVersion != "" || status.RestartNeeded {
		t.Fatalf("stopped status = %#v", status)
	}
}

// A refused selection leaves the running bundle untouched.
func TestHostValidationRefusalLeavesOldBundleRunning(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	first, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	changed := writeHostBundle(t, fixture, "2.0.0", nil)
	selectTestBundle(t, fixture.registry, changed)
	// The selected bundle's bytes no longer match what was installed.
	if err := os.WriteFile(filepath.Join(filepath.Dir(changed), "fixture-service"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID); !errors.Is(err, ErrLaunchValidation) ||
		!errors.Is(err, ErrSelectionChanged) {
		t.Fatalf("restart onto a changed bundle = %v", err)
	}
	current := host.RuntimeStatus(projectRepositoryPluginID)
	if current.Generation != first.Generation || current.State != RuntimeRunning || current.Version != "1.0.0" {
		t.Fatalf("refused restart touched the running process: %#v", current)
	}
	if status := pluginStatus(t, host); status.PinnedVersion != "1.0.0" {
		t.Fatalf("refused restart replaced the launched bundle: %#v", status)
	}
}

// A new bundle that fails to start stays failed; the old bundle never runs
// in its place.
func TestHostFailedStartOnNewBundleDoesNotFallBack(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	_ = waitReadFile(t, paths.starts)
	broken := writeHostBundle(t, fixture, "2.0.0", nil)
	if err := os.WriteFile(filepath.Join(filepath.Dir(broken), "fixture-service"), []byte("not an executable format"), 0o700); err != nil {
		t.Fatal(err)
	}
	selectTestBundle(t, fixture.registry, broken)
	if _, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID); err == nil {
		t.Fatal("restart onto a broken executable succeeded")
	}
	time.Sleep(200 * time.Millisecond)
	status := pluginStatus(t, host)
	if status.PinnedVersion != "2.0.0" || status.RunningVersion != "" || status.RuntimeState == RuntimeRunning {
		t.Fatalf("failed start status = %#v", status)
	}
	if starts := waitReadFile(t, paths.starts); starts != "started\n" {
		t.Fatalf("the old bundle started again: %q", starts)
	}
}

// After a switch, crash recovery relaunches the newly launched bundle, not
// a later selection.
func TestHostRecoveryAfterSwitchUsesNewPin(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	second := writeHostBundle(t, fixture, "2.0.0", nil)
	selectTestBundle(t, fixture.registry, second)
	restarted, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil || restarted.Version != "2.0.0" {
		t.Fatalf("restart = %#v, %v", restarted, err)
	}
	selectTestBundle(t, fixture.registry, writeHostBundle(t, fixture, "3.0.0", nil))
	host.mu.Lock()
	process := host.processes[projectRepositoryPluginID]
	host.mu.Unlock()
	if err := process.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status := host.RuntimeStatus(projectRepositoryPluginID)
		if status.Generation > restarted.Generation && status.State == RuntimeRunning {
			if status.Version != "2.0.0" || status.ManifestPath != second {
				t.Fatalf("recovery after a switch ran other bytes: %#v", status)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("recovery did not start: %#v", host.RuntimeStatus(projectRepositoryPluginID))
}

// An install that lands after a restart captured its bundle only changes the
// selection: the restart launches what it captured and the newer selection
// shows as pending.
func TestHostConcurrentInstallDuringRestart(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	second := writeHostBundle(t, fixture, "2.0.0", nil)
	third := writeHostBundle(t, fixture, "3.0.0", nil)
	selectTestBundle(t, fixture.registry, second)
	host.afterLaunchCapture = func() { selectTestBundle(t, fixture.registry, third) }
	restarted, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID)
	host.afterLaunchCapture = nil
	if err != nil || restarted.Version != "2.0.0" || restarted.ManifestPath != second {
		t.Fatalf("restart = %#v, %v", restarted, err)
	}
	if status := pluginStatus(t, host); status.ObservedVersion != "3.0.0" || status.PinnedVersion != "2.0.0" || !status.RestartNeeded {
		t.Fatalf("newer selection is not pending: %#v", status)
	}
}

// A stop that cannot be proven starts nothing and says why.
func TestHostUnconfirmedStopStartsNothing(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	if _, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	_ = waitReadFile(t, paths.starts)
	// The running generation ignores TERM from its first instruction, so the
	// stop below depends only on the kill, which never lands.
	stubborn := writeHostBundle(t, fixture, "2.0.0", nil)
	script := "#!/bin/sh\ntrap '' TERM\ncat <&3 > \"$1\"\nprintf 'started\\n' >> \"$4\"\nwhile :; do sleep 1; done\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(stubborn), "fixture-service"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	selectTestBundle(t, fixture.registry, stubborn)
	running, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil || running.Version != "2.0.0" {
		t.Fatalf("restart onto the stubborn bundle = %#v, %v", running, err)
	}
	waitStarts := func(want string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for waitReadFile(t, paths.starts) != want {
			if time.Now().After(deadline) {
				t.Fatalf("starts = %q, want %q", waitReadFile(t, paths.starts), want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitStarts("started\nstarted\n")
	selectTestBundle(t, fixture.registry, writeHostBundle(t, fixture, "3.0.0", nil))
	host.terminateProcess = func(*exec.Cmd) error { return nil } // the kill never lands
	if _, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID); !errors.Is(err, ErrStopUnconfirmed) {
		t.Fatalf("restart with an unconfirmed stop = %v", err)
	}
	status := pluginStatus(t, host)
	if status.RuntimeState != RuntimeStopping || status.RuntimeReason != RuntimeReasonStopUnconfirmed ||
		status.RuntimeGeneration != running.Generation || status.PinnedVersion != "2.0.0" {
		t.Fatalf("unconfirmed stop status = %#v", status)
	}
	time.Sleep(100 * time.Millisecond)
	waitStarts("started\nstarted\n")
	host.terminateProcess = terminateOwnedProcess
	host.mu.Lock()
	process := host.processes[projectRepositoryPluginID]
	host.mu.Unlock()
	if err := process.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-process.done
	if status := pluginStatus(t, host); status.RuntimeState != RuntimeExited || status.RuntimeReason != "" {
		t.Fatalf("status after the old process exited = %#v", status)
	}
}

// Requests during an in-flight transition fail at once with busy, naming
// it, and change nothing; a recovery that fires then stands down.
func TestHostTransitionsAreBusyNotQueued(t *testing.T) {
	fixture, host, paths := newHostFixture(t, false, false)
	first, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	_ = waitReadFile(t, paths.starts)
	for _, transition := range []string{"restart", "recovery"} {
		release, err := host.beginTransition(projectRepositoryPluginID, transition)
		if err != nil {
			t.Fatal(err)
		}
		calls := map[string]func() error{
			"restart": func() error {
				_, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID)
				return err
			},
			"start": func() error {
				_, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
				return err
			},
			"enable": func() error {
				_, err := host.Enable(context.Background(), fixture.actor, projectRepositoryPluginID, EnableRequest{ExpectedRevision: 1})
				return err
			},
			"disable": func() error {
				_, err := host.Disable(context.Background(), fixture.actor, projectRepositoryPluginID)
				return err
			},
		}
		for name, call := range calls {
			started := time.Now()
			err := call()
			var busy *BusyError
			if !errors.As(err, &busy) || !errors.Is(err, ErrPluginBusy) || busy.Transition != transition {
				t.Fatalf("%s during %s = %v", name, transition, err)
			}
			if time.Since(started) > 200*time.Millisecond {
				t.Fatalf("%s waited behind %s", name, transition)
			}
		}
		release()
	}
	if enablement, err := fixture.repository.Get(context.Background(), projectRepositoryPluginID); err != nil || !enablement.Enabled || enablement.Revision != 1 {
		t.Fatalf("a busy request changed enablement: %#v, %v", enablement, err)
	}
	if current := host.RuntimeStatus(projectRepositoryPluginID); current.Generation != first.Generation || current.State != RuntimeRunning {
		t.Fatalf("a busy request changed the process: %#v", current)
	}

	// A recovery that fires while a requested transition is in flight
	// stands down instead of running after it.
	release, err := host.beginTransition(projectRepositoryPluginID, "restart")
	if err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	process := host.processes[projectRepositoryPluginID]
	host.mu.Unlock()
	if err := process.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-process.done
	time.Sleep(400 * time.Millisecond) // past the first recovery delay
	release()
	host.mu.Lock()
	pending := host.recoveryPending[projectRepositoryPluginID]
	host.mu.Unlock()
	if current := host.RuntimeStatus(projectRepositoryPluginID); current.State != RuntimeExited || pending {
		t.Fatalf("recovery ran during a requested transition: %#v, pending=%t", current, pending)
	}
	if starts := waitReadFile(t, paths.starts); starts != "started\n" {
		t.Fatalf("recovery started a process: %q", starts)
	}
}

// Restart, a failed startup on the new bundle, then Turn off and on: the
// enablement revision advances, so agents from before do not come back,
// whatever the setting (R3).
func TestHostRestartFailedThenOffAndOnChangesAuthority(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	ctx := context.Background()
	if _, err := host.Start(ctx, fixture.actor, projectRepositoryPluginID); err != nil {
		t.Fatal(err)
	}
	before, err := fixture.repository.Get(ctx, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	broken := writeHostBundle(t, fixture, "2.0.0", nil)
	if err := os.WriteFile(filepath.Join(filepath.Dir(broken), "fixture-service"), []byte("not an executable format"), 0o700); err != nil {
		t.Fatal(err)
	}
	selectTestBundle(t, fixture.registry, broken)
	if _, err := host.Restart(ctx, fixture.actor, projectRepositoryPluginID); err == nil {
		t.Fatal("restart onto a broken executable succeeded")
	}
	disabled, err := host.Disable(ctx, fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	selectTestBundle(t, fixture.registry, writeHostBundle(t, fixture, "3.0.0", nil))
	enabled, err := host.Enable(ctx, fixture.actor, projectRepositoryPluginID, EnableRequest{ExpectedRevision: disabled.Enablement.Revision})
	if err != nil || enabled.StartFailure != "" {
		t.Fatalf("enable = %#v, %v", enabled, err)
	}
	if enabled.Enablement.Revision <= before.Revision || enabled.Enablement.ServiceID != before.ServiceID {
		t.Fatalf("turn off and on kept the old authority: before %#v, after %#v", before, enabled.Enablement)
	}
	if current := host.RuntimeStatus(projectRepositoryPluginID); current.Version != "3.0.0" || current.State != RuntimeRunning {
		t.Fatalf("enable after the failure = %#v", current)
	}
}

// A requested launch cancelled before it stops anything leaves the running
// bundle and frees the plugin for the next request.
func TestHostCancelledRestartLeavesOldBundleRunning(t *testing.T) {
	fixture, host, _ := newHostFixture(t, false, false)
	first, err := host.Start(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil {
		t.Fatal(err)
	}
	selectTestBundle(t, fixture.registry, writeHostBundle(t, fixture, "2.0.0", nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := host.Restart(ctx, fixture.actor, projectRepositoryPluginID); err == nil {
		t.Fatal("a cancelled restart succeeded")
	}
	if current := host.RuntimeStatus(projectRepositoryPluginID); current.Generation != first.Generation || current.State != RuntimeRunning {
		t.Fatalf("a cancelled restart touched the running process: %#v", current)
	}
	restarted, err := host.Restart(context.Background(), fixture.actor, projectRepositoryPluginID)
	if err != nil || restarted.Version != "2.0.0" {
		t.Fatalf("restart after a cancelled one = %#v, %v", restarted, err)
	}
}
