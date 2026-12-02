//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
)

func TestProjectRuntimeBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process lifecycle fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	const roomRunning = "Room running.\n"
	startAndReadStatus := func(directory string) string {
		t.Helper()
		if output := harness.mustRun(t, directory, "start"); output != roomRunning {
			t.Errorf("start output = %q, want %q", output, roomRunning)
		}
		return harness.mustRun(t, directory, "status")
	}

	first := harness.newProject(t, "first")
	second := harness.newProject(t, "second")
	firstStatus := startAndReadStatus(first)
	secondStatus := startAndReadStatus(second)
	firstPID := statusPID(t, firstStatus)
	secondPID := statusPID(t, secondStatus)
	if firstPID == secondPID {
		t.Fatal("two projects reused one server process")
	}
	if statusField(firstStatus, "Socket") == statusField(secondStatus, "Socket") {
		t.Fatal("two projects reused one socket")
	}
	if statusField(firstStatus, "Manual hold") != "true" || statusField(secondStatus, "Manual hold") != "true" {
		t.Fatal("detached up did not establish manual holds")
	}
	harness.deferDown(t, first)
	harness.deferDown(t, second)

	// A detached child owns a distinct session, so signalling the activating
	// launcher's process group cannot stop the shared room. Launch
	// from a nested directory at the same time to prove the child uses the
	// resolved project root as its explicit working directory.
	detached := harness.newProject(t, "detached-session")
	nested := filepath.Join(detached, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	detachedCommand := exec.Command("sh", "-c", `"$1" start && exec sleep 30`,
		"runtime-detached-launcher", harness.projectBinary(detached))
	detachedCommand.Dir = nested
	detachedCommand.Env = append([]string{}, harness.env...)
	detachedCommand.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var detachedOutput strings.Builder
	detachedCommand.Stdout = &detachedOutput
	detachedCommand.Stderr = &detachedOutput
	if err := detachedCommand.Start(); err != nil {
		t.Fatal(err)
	}
	launcherPID := detachedCommand.Process.Pid
	launcherDone := false
	t.Cleanup(func() {
		if !launcherDone {
			_ = syscall.Kill(-launcherPID, syscall.SIGKILL)
		}
	})
	waitForState(t, harness, detached, "running")
	detachedStatus := harness.mustRun(t, detached, "status")
	detachedPID := statusPID(t, detachedStatus)
	if cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", detachedPID)); err != nil || cwd != detached {
		t.Fatalf("detached child cwd=%q err=%v, want %q", cwd, err, detached)
	}
	if err := syscall.Kill(-launcherPID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitErr := detachedCommand.Wait()
	launcherDone = true
	if waitErr == nil {
		t.Fatal("signalled detached launcher exited successfully")
	}
	time.Sleep(250 * time.Millisecond)
	if after := harness.mustRun(t, detached, "status"); statusPID(t, after) != detachedPID || statusField(after, "State") != "running" {
		t.Fatalf("activator process-group signal stopped detached child: %s", after)
	}
	harness.deferDown(t, detached)

	harness.mustRun(t, first, "stop")
	secondAfterFirstStop := harness.mustRun(t, second, "status")
	if statusPID(t, secondAfterFirstStop) != secondPID {
		t.Fatal("stopping first project affected second project")
	}

	racing := harness.newProject(t, "racing")
	harness.deferDown(t, racing)
	const starters = 12
	outputs := make(chan string, starters)
	errorsFound := make(chan error, starters)
	start := make(chan struct{})
	var group sync.WaitGroup
	for range starters {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			output, err := harness.run(racing, nil, "start")
			if err != nil {
				errorsFound <- fmt.Errorf("start: %w: %s", err, output)
				return
			}
			if output != roomRunning {
				errorsFound <- fmt.Errorf("start output = %q, want %q", output, roomRunning)
				return
			}
			output, err = harness.run(racing, nil, "status")
			if err != nil {
				errorsFound <- fmt.Errorf("status: %w: %s", err, output)
				return
			}
			outputs <- output
		}()
	}
	close(start)
	group.Wait()
	close(outputs)
	close(errorsFound)
	for err := range errorsFound {
		t.Error(err)
	}
	winnerPID := 0
	for output := range outputs {
		pid := statusPID(t, output)
		if winnerPID == 0 {
			winnerPID = pid
		}
		if pid != winnerPID {
			t.Errorf("racing starter PID = %d, want %d", pid, winnerPID)
		}
	}
	if winnerPID == 0 {
		t.Fatal("no racing starter succeeded")
	}
	if err := syscall.Kill(winnerPID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitForProcessExit(t, winnerPID)
	recovered := startAndReadStatus(racing)
	recoveredPID := statusPID(t, recovered)
	if recoveredPID == winnerPID {
		t.Fatal("crashed server PID was reused as healthy")
	}

	hung := harness.newProject(t, "hung-force-down")
	hungStatus := startAndReadStatus(hung)
	hungPID := statusPID(t, hungStatus)
	hungTicks, err := localruntime.ProcessStartTicks(hungPID)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(hungPID, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if ticks, tickErr := localruntime.ProcessStartTicks(hungPID); tickErr == nil && ticks == hungTicks {
			_ = syscall.Kill(hungPID, syscall.SIGKILL)
		}
	})
	if output, err := harness.run(hung, nil, "stop"); err == nil || !strings.Contains(output, "health is unavailable") {
		t.Fatalf("ordinary down of stopped server err=%v output=%q", err, output)
	}
	if _, err := harness.run(hung, nil, "stop", "--force"); err != nil {
		t.Fatalf("force down of stopped owned server: %v", err)
	}
	waitForProcessExit(t, hungPID)
	restarted := startAndReadStatus(hung)
	restartedPID := statusPID(t, restarted)
	if restartedPID == hungPID {
		t.Fatal("clean restart reused the forced-down process")
	}
	harness.deferDown(t, hung)

	hungProject, err := project.Discover(context.Background(), hung)
	if err != nil {
		t.Fatal(err)
	}
	hungPaths, err := localruntime.ResolvePaths(hungProject.Root, hungProject.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	restartedDescriptor, err := localruntime.ReadDescriptor(hungPaths.DescriptorPath)
	if err != nil {
		t.Fatal(err)
	}
	writeDescriptor := func(value localruntime.Descriptor) {
		t.Helper()
		encoded, encodeErr := json.Marshal(value)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		if writeErr := os.WriteFile(hungPaths.DescriptorPath, append(encoded, '\n'), 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	mismatchedStart := restartedDescriptor
	mismatchedStart.ProcessStartTicks++
	writeDescriptor(mismatchedStart)
	if output, err := harness.run(hung, nil, "stop", "--force"); err == nil || !strings.Contains(output, "stale descriptor") {
		t.Fatalf("force accepted mismatched start identity err=%v output=%q", err, output)
	}
	if !processAlive(restartedPID) {
		t.Fatal("mismatched start identity signalled the server")
	}
	respondingConflict := restartedDescriptor
	respondingConflict.InstanceNonce = strings.Repeat("b", 32)
	writeDescriptor(respondingConflict)
	if output, err := harness.run(hung, nil, "stop", "--force"); err == nil || !strings.Contains(output, "health identity does not match") {
		t.Fatalf("force accepted responding identity conflict err=%v output=%q", err, output)
	}
	if !processAlive(restartedPID) {
		t.Fatal("responding identity conflict signalled the server")
	}
	writeDescriptor(restartedDescriptor)

	stale := harness.newProject(t, "stale")
	selected, err := project.Discover(context.Background(), stale)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	ticks, err := localruntime.ProcessStartTicks(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	device, inode, err := localruntime.RootFileIdentity(selected.Root)
	if err != nil {
		t.Fatal(err)
	}
	staleDescriptor := localruntime.Descriptor{
		ProjectRoot: selected.Root, ProjectRootDevice: device, ProjectRootInode: inode,
		FormatVersion:     localruntime.DescriptorFormatVersion,
		ProtocolVersion:   localruntime.ProtocolVersion,
		ProjectID:         selected.Binding.ProjectID,
		PID:               os.Getpid(),
		ProcessStartTicks: ticks + 1,
		InstanceNonce:     strings.Repeat("a", 32),
		SocketPath:        paths.SocketPath,
		State:             localruntime.StateReady,
	}
	encoded, err := json.Marshal(staleDescriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.DescriptorPath, append(encoded, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	staleRecovered := startAndReadStatus(stale)
	if statusPID(t, staleRecovered) == os.Getpid() {
		t.Fatal("stale PID-start descriptor was adopted")
	}
	harness.deferDown(t, stale)

	incompatible := harness.newProject(t, "incompatible")
	incompatibleProject, err := project.Discover(context.Background(), incompatible)
	if err != nil {
		t.Fatal(err)
	}
	incompatiblePaths, err := localruntime.ResolvePaths(incompatibleProject.Root, incompatibleProject.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	incompatibleDescriptor := staleDescriptor
	incompatibleDescriptor.ProjectID = incompatibleProject.Binding.ProjectID
	incompatibleDescriptor.ProtocolVersion = localruntime.ProtocolVersion + 1
	incompatibleDescriptor.SocketPath = incompatiblePaths.SocketPath
	encoded, err = json.Marshal(incompatibleDescriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(incompatiblePaths.DescriptorPath, append(encoded, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	incompatibleStatus := harness.mustRun(t, incompatible, "status", "--json")
	var incompatibleDocument struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(incompatibleStatus), &incompatibleDocument); err != nil || incompatibleDocument.State != "incompatible" {
		t.Fatalf("incompatible status=%q decoded=%#v err=%v", incompatibleStatus, incompatibleDocument, err)
	}
	if output, err := harness.run(incompatible, nil, "start"); err == nil || !strings.Contains(output, "unsupported protocol_version") {
		t.Fatalf("incompatible start err=%v output=%q", err, output)
	}

	window := harness.newProject(t, "publication-window")
	output, err := harness.run(window, []string{"TEAMUP_TEST_CRASH_BEFORE_PUBLISH=1"}, "start")
	if err == nil {
		t.Fatalf("crash-window activator succeeded: %s", output)
	}
	windowProject, err := project.Discover(context.Background(), window)
	if err != nil {
		t.Fatal(err)
	}
	windowPaths, err := localruntime.ResolvePaths(windowProject.Root, windowProject.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	waitForAbsent(t, windowPaths.SocketPath)
	if _, err := os.Stat(windowPaths.DescriptorPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pre-publication crash left descriptor: %v", err)
	}
	harness.mustRun(t, window, "start")
	harness.deferDown(t, window)
	for attempt := range 5 {
		ackWindow := harness.newProject(t, fmt.Sprintf("ack-window-%d", attempt))
		output, err = harness.run(ackWindow, []string{"TEAMUP_TEST_CRASH_BEFORE_HANDSHAKE=1"}, "start")
		if err == nil {
			t.Fatalf("ack-window activator succeeded: %s", output)
		}
		ackProject, discoverErr := project.Discover(context.Background(), ackWindow)
		if discoverErr != nil {
			t.Fatal(discoverErr)
		}
		ackPaths, pathsErr := localruntime.ResolvePaths(ackProject.Root, ackProject.Binding.ProjectID)
		if pathsErr != nil {
			t.Fatal(pathsErr)
		}
		waitForAbsent(t, ackPaths.SocketPath)
		harness.mustRun(t, ackWindow, "start")
		harness.deferDown(t, ackWindow)
	}

	onDemand := harness.newProject(t, "on-demand")
	harness.mustRun(t, onDemand, "config", "set", "on_demand", "false")
	held := startAndReadStatus(onDemand)
	heldPID := statusPID(t, held)
	reusedWhileOff := harness.mustRun(t, onDemand, "server", "ensure")
	if statusPID(t, reusedWhileOff) != heldPID || statusField(reusedWhileOff, "On-demand") != "false" {
		t.Fatalf("disabled ensure did not reuse healthy server: %s", reusedWhileOff)
	}
	harness.mustRun(t, onDemand, "stop")
	if output, err := harness.run(onDemand, nil, "server", "ensure"); err == nil || !strings.Contains(output, "disabled") {
		t.Fatalf("cold disabled ensure: err=%v output=%q", err, output)
	}
	harness.mustRun(t, onDemand, "config", "set", "on_demand", "true")
	harness.mustRun(t, onDemand, "server", "ensure")
	harness.mustRun(t, onDemand, "__test", "hold", "on")
	time.Sleep(350 * time.Millisecond)
	heldStatus := harness.mustRun(t, onDemand, "status")
	if statusField(heldStatus, "State") == "not_running" {
		t.Fatal("a work hold did not keep the server up")
	}
	harness.mustRun(t, onDemand, "__test", "hold", "off")
	waitForState(t, harness, onDemand, "not_running")

	foreground := harness.newProject(t, "foreground")
	command := harness.command(foreground, nil, "start", "--foreground")
	foregroundOutput, err := os.CreateTemp(t.TempDir(), "foreground")
	if err != nil {
		t.Fatal(err)
	}
	defer foregroundOutput.Close()
	command.Stdout = foregroundOutput
	command.Stderr = foregroundOutput
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	harness.deferDown(t, foreground)
	readForegroundOutput := func() string {
		t.Helper()
		output, err := os.ReadFile(foregroundOutput.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(output)
	}
	waitForState(t, harness, foreground, "running")
	deadline := time.Now().Add(time.Second)
	for !strings.Contains(readForegroundOutput(), roomRunning) {
		if time.Now().After(deadline) {
			t.Error("foreground start did not print the room line while running")
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	harness.mustRun(t, foreground, "stop")
	if err := command.Wait(); err != nil {
		t.Fatalf("foreground up exit: %v; output=%s", err, readForegroundOutput())
	}
	foregroundText := readForegroundOutput()
	if strings.Count(foregroundText, roomRunning) != 1 {
		t.Errorf("foreground output must contain exactly one room line: %s", foregroundText)
	}
	if final := statusField(foregroundText, "State"); final != "not_running" {
		t.Fatalf("foreground final state = %q; output=%s", final, foregroundText)
	}

	serialized := harness.newProject(t, "serialized-stop")
	started, err := harness.run(serialized, []string{"TEAMUP_TEST_SHUTDOWN_DELAY=300ms"}, "start")
	if err != nil {
		t.Fatalf("start delayed-shutdown server: %v\n%s", err, started)
	}
	serializedProject, err := project.Discover(context.Background(), serialized)
	if err != nil {
		t.Fatal(err)
	}
	serializedPaths, err := localruntime.ResolvePaths(serializedProject.Root, serializedProject.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	downCommand := harness.command(serialized, nil, "stop")
	var downOutput strings.Builder
	downCommand.Stdout = &downOutput
	downCommand.Stderr = &downOutput
	if err := downCommand.Start(); err != nil {
		t.Fatal(err)
	}
	waitForDescriptorState(t, serializedPaths.DescriptorPath, localruntime.StateStopping)
	upDone := make(chan error, 1)
	go func() {
		_, upErr := harness.run(serialized, nil, "start")
		upDone <- upErr
	}()
	select {
	case err := <-upDone:
		t.Fatalf("replacement activation escaped stopping lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := downCommand.Wait(); err != nil {
		t.Fatalf("delayed down: %v\n%s", err, downOutput.String())
	}
	select {
	case err := <-upDone:
		if err != nil {
			t.Fatalf("replacement activation after stop: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("replacement activation remained blocked after stop")
	}
	harness.deferDown(t, serialized)

	for attempt := range 5 {
		idleRace := harness.newProject(t, fmt.Sprintf("idle-down-race-%d", attempt))
		if output, err := harness.run(idleRace, []string{"TEAMUP_TEST_IDLE_TIMEOUT=80ms"}, "server", "ensure"); err != nil {
			t.Fatalf("start idle-race server: %v\n%s", err, output)
		}
		time.Sleep(65 * time.Millisecond)
		startedAt := time.Now()
		if output, err := harness.run(idleRace, nil, "stop"); err != nil {
			t.Fatalf("down racing idle shutdown: %v\n%s", err, output)
		}
		if elapsed := time.Since(startedAt); elapsed > time.Second {
			t.Fatalf("down racing idle shutdown took %s", elapsed)
		}
	}

	for attempt := range 5 {
		timerRace := harness.newProject(t, fmt.Sprintf("timer-race-%d", attempt))
		// Leave enough scheduling margin for race-instrumented subprocesses. The
		// second wait still crosses the configured idle deadline (300 ms from
		// the hold request, room.md §5: no start-up grace), proving that a hold
		// found by the drain check keeps the server up.
		if output, err := harness.run(timerRace, []string{"TEAMUP_TEST_IDLE_TIMEOUT=300ms"}, "server", "ensure"); err != nil {
			t.Fatalf("start timer-race server: %v\n%s", err, output)
		}
		time.Sleep(150 * time.Millisecond)
		harness.mustRun(t, timerRace, "__test", "hold", "on")
		time.Sleep(350 * time.Millisecond)
		status := harness.mustRun(t, timerRace, "status")
		if statusField(status, "State") == "not_running" {
			t.Fatal("idle drain beat a work hold")
		}
		harness.mustRun(t, timerRace, "stop")
	}
}

func TestRuntimeStatusAndCurrentServerLog(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process lifecycle fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	root := harness.newProject(t, "observable")
	selected, err := project.Discover(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	var before struct {
		State         string `json:"state"`
		Reachable     bool   `json:"reachable"`
		Compatibility string `json:"compatibility"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, root, "status", "--json")), &before); err != nil {
		t.Fatal(err)
	}
	if before.State != "not_running" || before.Reachable || before.Compatibility != "unknown" {
		t.Fatalf("offline status = %#v", before)
	}
	harness.mustRun(t, root, "start")
	harness.deferDown(t, root)
	var running struct {
		ProjectID         string `json:"project_id"`
		State             string `json:"state"`
		PID               int    `json:"pid"`
		ProcessStartTicks uint64 `json:"process_start_ticks"`
		ProtocolVersion   int    `json:"protocol_version"`
		Compatibility     string `json:"compatibility"`
		Reachable         bool   `json:"reachable"`
		LiveDataAvailable bool   `json:"live_data_available"`
		ManualHold        bool   `json:"manual_hold"`
	}
	if err := json.Unmarshal([]byte(harness.mustRun(t, root, "status", "--json")), &running); err != nil {
		t.Fatal(err)
	}
	if running.ProjectID != selected.Binding.ProjectID || running.State != "running" || running.PID <= 0 ||
		running.ProcessStartTicks == 0 || running.ProtocolVersion != localruntime.ProtocolVersion ||
		running.Compatibility != "compatible" || !running.Reachable || !running.LiveDataAvailable || !running.ManualHold {
		t.Fatalf("running status = %#v", running)
	}
	// A12 item 2: the current start's log is logs/server.log, private to the owner.
	logPath := filepath.Join(root, ".teamup", "logs", "server.log")
	if info, err := os.Stat(logPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("server log mode = %v, err = %v", info, err)
	}
	// The startup record file (latest-startup.json) is replaced by server.log
	// (A12 item 2). Project, protocol, compatibility and manual hold stay
	// covered by the status above. Answer to Q1: no record; the first line of
	// server.log at each start is "Teamup <executable version> starting at
	// <UTC RFC 3339>".
	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	firstLine := strings.SplitN(string(logData), "\n", 2)[0]
	startLine := regexp.MustCompile(`^Teamup \S+ starting at (\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z)$`)
	if m := startLine.FindStringSubmatch(firstLine); m == nil {
		t.Fatalf("first line of server.log = %q, want %q", firstLine, "Teamup <executable version> starting at <UTC RFC 3339>")
	} else if started, err := time.Parse(time.RFC3339Nano, m[1]); err != nil {
		t.Fatalf("server.log start time %q is not RFC 3339: %v", m[1], err)
	} else if _, offset := started.Zone(); offset != 0 || !strings.HasSuffix(m[1], "Z") {
		t.Fatalf("server.log start time %q is not UTC (zero offset written as Z)", m[1])
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup", "logs", "latest-startup.json")); err == nil {
		t.Fatal("latest-startup.json still exists; A12 replaces it with server.log")
	}
}

// Answer to Q2 (accepted): if logs/server.log cannot be created the room still
// starts, `start` exits 0 and says on stderr "Couldn't write
// logs/server.log: <reason>. Teamup is running without a log." This replaces
// the retired TestDiagnosticFailureDoesNotBlockStartup.
func TestServerLogFailureDoesNotBlockStartup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping process lifecycle fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	root := harness.newProject(t, "server-log-failure")
	if err := os.MkdirAll(filepath.Join(root, ".teamup", "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".teamup", "logs", "server.log"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The streams are captured separately: the warning must be on stderr.
	up := harness.command(root, nil, "start")
	var stdout, stderr bytes.Buffer
	up.Stdout, up.Stderr = &stdout, &stderr
	if err := up.Run(); err != nil {
		t.Fatalf("startup failed because the server log could not be written: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	harness.deferDown(t, root)
	warning := regexp.MustCompile(`Couldn't write logs/server\.log: .+\. Teamup is running without a log\.`)
	if !warning.MatchString(stderr.String()) {
		t.Fatalf("stderr does not say the room is running without a log: stderr %q, stdout %q", stderr.String(), stdout.String())
	}
	if warning.MatchString(stdout.String()) {
		t.Fatalf("the warning must be on stderr, not stdout: stdout %q", stdout.String())
	}
	if !strings.Contains(harness.mustRun(t, root, "status"), "Reachable: true") {
		t.Fatal("server was not reachable after the server log failure")
	}
}

type runtimeHarness struct {
	root  string
	bin   string
	entry string
	env   []string
}

func newRuntimeHarness(t *testing.T) *runtimeHarness {
	t.Helper()
	// The scratch root follows TMPDIR (else /tmp), so a runner can put it on
	// a disk-backed volume. Keep TMPDIR short: the harness's Unix sockets live
	// under it and a socket path is limited to 108 bytes.
	root, err := os.MkdirTemp("", "tu-r1-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove runtime test scratch: %v", err)
		}
	})
	cacheOutput, err := exec.Command("go", "env", "GOMODCACHE", "GOCACHE").Output()
	if err != nil {
		t.Fatalf("resolve shared Go test caches: %v", err)
	}
	caches := strings.Split(strings.TrimSpace(string(cacheOutput)), "\n")
	if len(caches) != 2 || caches[0] == "" || caches[1] == "" {
		t.Fatalf("invalid Go cache paths: %q", cacheOutput)
	}
	bin := filepath.Join(root, "teamup")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = "."
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build teamup: %v\n%s", err, output)
	}
	entry := filepath.Join(root, "teamup-entry")
	buildEntry := exec.Command("go", "build", "-o", entry, "../teamup")
	buildEntry.Dir = "."
	buildEntry.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
	if output, err := buildEntry.CombinedOutput(); err != nil {
		t.Fatalf("build teamup entry: %v\n%s", err, output)
	}
	home := filepath.Join(root, "home")
	runtimeDirectory := filepath.Join(root, "run")
	for _, directory := range []string{home, runtimeDirectory} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(),
		// Isolate application state, not Go's read-only module cache: the
		// installer invokes Go, and a cache under the test home prevents cleanup.
		"GOMODCACHE="+caches[0],
		"GOCACHE="+caches[1],
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_RUNTIME_DIR="+runtimeDirectory,
		"TEAMUP_ENABLE_TEST_COMMANDS=1",
		"TEAMUP_TEST_IDLE_TIMEOUT=200ms",
	)
	for _, value := range env {
		parts := strings.SplitN(value, "=", 2)
		if len(parts) == 2 {
			t.Setenv(parts[0], parts[1])
		}
	}
	return &runtimeHarness{root: root, bin: bin, entry: entry, env: env}
}

func (harness *runtimeHarness) newProject(t *testing.T, name string) string {
	t.Helper()
	return harness.newProjectAt(t, filepath.Join(harness.root, name))
}

// newProjectAt creates a disposable project at an exact path the caller owns,
// for a harness that must run in a particular (for example, trusted) folder.
func (harness *runtimeHarness) newProjectAt(t *testing.T, path string) string {
	t.Helper()
	if err := claimFreshDir(path); err != nil {
		t.Fatal(err)
	}
	harness.mustRun(t, harness.root, "init", path)
	// Black-box flows verify wake, read and acknowledge routing, not the
	// normal-delay countdown, so each admission must wake without a 60s wait.
	setConfigInt(t, path, "normal_delay_ms", 0)
	install := exec.Command(harness.entry, "install", harness.bin)
	install.Dir = path
	install.Env = append([]string{}, harness.env...)
	if output, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install project executable: %v\n%s", err, output)
	}
	first, err := project.Discover(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	harness.mustRun(t, harness.root, "init", path)
	second, err := project.Discover(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if first.Binding.ProjectID != second.Binding.ProjectID {
		t.Fatal("idempotent init changed project identity")
	}
	return path
}

// claimFreshDir creates path as a new directory, refusing one that already
// exists, so a test never adopts (and later removes) a folder it did not make.
func claimFreshDir(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil {
		return fmt.Errorf("claim fresh project folder: %w", err)
	}
	return nil
}

func (harness *runtimeHarness) command(directory string, extraEnvironment []string, arguments ...string) *exec.Cmd {
	selectedBinary := harness.projectBinary(directory)
	if info, err := os.Lstat(selectedBinary); err != nil || !info.Mode().IsRegular() {
		selectedBinary = harness.bin // Before init/install, only bootstrap commands are valid.
	}
	command := exec.Command(selectedBinary, arguments...)
	command.Dir = directory
	command.Env = append(append([]string{}, harness.env...), extraEnvironment...)
	return command
}

func (harness *runtimeHarness) projectBinary(projectPath string) string {
	return filepath.Join(projectPath, ".teamup", "programs", "core", "teamup-core")
}

func (harness *runtimeHarness) run(directory string, extraEnvironment []string, arguments ...string) (string, error) {
	output, err := harness.command(directory, extraEnvironment, arguments...).CombinedOutput()
	return string(output), err
}

func (harness *runtimeHarness) mustRun(t *testing.T, directory string, arguments ...string) string {
	t.Helper()
	output, err := harness.run(directory, nil, arguments...)
	if err != nil {
		t.Fatalf("teamup %v: %v\n%s", arguments, err, output)
	}
	return output
}

func (harness *runtimeHarness) deferDown(t *testing.T, projectPath string) {
	t.Helper()
	t.Cleanup(func() { _, _ = harness.run(projectPath, nil, "stop", "--force") })
}

func statusField(output, name string) string {
	prefix := name + ": "
	value := ""
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			value = strings.TrimPrefix(line, prefix)
		}
	}
	return value
}

func statusPID(t *testing.T, output string) int {
	t.Helper()
	pid, err := strconv.Atoi(statusField(output, "PID"))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid status PID: %v; output=%s", err, output)
	}
	return pid
}

func waitForProcessExit(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := localruntime.ProcessStartTicks(pid); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d did not exit", pid)
}

func processAlive(pid int) bool {
	_, err := localruntime.ProcessStartTicks(pid)
	return err == nil
}

func waitForAbsent(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.HasPrefix(path, "@") {
			connection, err := net.DialTimeout("unix", path, 100*time.Millisecond)
			if err != nil {
				return
			}
			_ = connection.Close()
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("path remained after deadline: %s", path)
}

func waitForState(t *testing.T, harness *runtimeHarness, projectPath, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		output, err := harness.run(projectPath, nil, "status")
		if err == nil && statusField(output, "State") == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("project did not reach state %s", want)
}

func waitForDescriptorState(t *testing.T, path string, want localruntime.RuntimeState) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		descriptor, err := localruntime.ReadDescriptor(path)
		if err == nil && descriptor.State == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("descriptor did not reach state %s", want)
}

// Reading the room or a status report is never activity: on a stopped
// on-demand server these commands report that it is not running and leave it
// stopped. A change to the room is a use and starts it. "chat settings" is
// retired from the stopped-read list: the command and its room_settings route
// are gone (P2 D14); "config show" reads files and works with the room
// stopped by design (D9), and "config set" with it stopped writes the file
// without starting the room, so the change-starts-the-room oracle now uses
// "chat status".
func TestReadOnlyCommandsNeverStartTheServer(t *testing.T) {
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "read-only-passive")
	harness.deferDown(t, projectPath)
	harness.mustRun(t, projectPath, "config", "set", "on_demand", "true")
	harness.mustRun(t, projectPath, "server", "ensure")
	harness.mustRun(t, projectPath, "stop")
	for _, command := range [][]string{
		{"members"}, {"channels"}, {"snapshot"}, {"history"},
		{"inbox"}, {"deliveries"},
		{"plugin", "status", "teamup.session-manager"}, {"service", "operations", "teamup.session-manager"},
	} {
		output, err := harness.run(projectPath, nil, command...)
		if err == nil {
			t.Fatalf("%v succeeded on a stopped server: %s", command, output)
		}
		if state := statusField(harness.mustRun(t, projectPath, "status"), "State"); state != "not_running" {
			t.Fatalf("%v started the server (state %s): %s", command, state, output)
		}
	}
	harness.mustRun(t, projectPath, "presence", "available")
	if state := statusField(harness.mustRun(t, projectPath, "status"), "State"); state != "running" {
		t.Fatalf("a settings change did not start the server: state %s", state)
	}
}

// setConfigInt sets one integer key in a project's config/settings.json,
// keeping every other key. A missing file starts from format_version 2.
func setConfigInt(t *testing.T, projectPath, name string, value int64) {
	t.Helper()
	path := filepath.Join(projectPath, ".teamup", "config", "settings.json")
	document := map[string]any{"format_version": 2}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	document[name] = value
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
