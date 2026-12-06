package parentexit

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsParentPipeEOF(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const marker = "TEAMUP_TEST_PARENT_EXIT"
	switch os.Getenv(marker) {
	case "pipe":
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		watched, stop, err := Notify(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		if _, present := os.LookupEnv(environment); present {
			t.Fatal("the inherited handle escaped into the environment")
		}
		<-watched.Done()
		if ctx.Err() != nil {
			t.Fatal("parent pipe never reached EOF")
		}
		return
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestWindowsParentPipeEOF$")
	cmd.Env = append(os.Environ(), marker+"=pipe")
	pipe, err := Attach(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer pipe.Close()
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pipe.Started()
	pipe.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsJobKillsChildAndGrandchild(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const marker = "TEAMUP_TEST_PARENT_EXIT"
	const directory = "TEAMUP_TEST_PARENT_EXIT_DIR"
	role := os.Getenv(marker)
	helper := func(role, dir string) *exec.Cmd {
		command := exec.Command(executable, "-test.run=^TestWindowsJobKillsChildAndGrandchild$")
		command.Env = append(os.Environ(), marker+"="+role, directory+"="+dir)
		command.Stderr = os.Stderr
		return command
	}
	switch role {
	case "parent":
		cmd := helper("child", os.Getenv(directory))
		pipe, err := Attach(cmd)
		if err != nil {
			t.Fatal(err)
		}
		defer pipe.Close()
		if err := StartOwned(cmd, pipe, false, (*exec.Cmd).Start); err != nil {
			t.Fatal(err)
		}
		pipe.Started()
		if err := WaitOwned(cmd); err != nil {
			t.Fatal(err)
		}
		return
	case "child":
		dir := os.Getenv(directory)
		descendant := helper("grandchild", dir)
		if err := descendant.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = descendant.Process.Kill(); _ = descendant.Wait() }()
		if err := os.WriteFile(filepath.Join(dir, "pids"), []byte(fmt.Sprintf("%d %d\n", os.Getpid(), descendant.Process.Pid)), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		return
	case "grandchild":
		time.Sleep(30 * time.Second)
		return
	}

	dir := t.TempDir()
	parent := helper("parent", dir)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Process.Kill(); _ = parent.Wait() }()
	var childPID, grandchildPID uint32
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		pids, err := os.ReadFile(filepath.Join(dir, "pids"))
		if err == nil {
			if count, _ := fmt.Sscan(string(pids), &childPID, &grandchildPID); count == 2 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("child and grandchild did not start")
		}
	}
	handles := make([]windows.Handle, 0, 2)
	for _, pid := range []uint32{childPID, grandchildPID} {
		handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(handle)
		handles = append(handles, handle)
	}
	started := time.Now()
	taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	if output, err := exec.CommandContext(t.Context(), taskkill, "/F", "/PID", strconv.Itoa(parent.Process.Pid)).CombinedOutput(); err != nil {
		t.Fatalf("taskkill: %v: %s", err, output)
	}
	remaining := 2*time.Second - time.Since(started)
	if remaining <= 0 {
		t.Fatal("taskkill exceeded the 2 second bound")
	}
	event, err := windows.WaitForMultipleObjects(handles, true, uint32(remaining.Milliseconds()))
	if err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("child and grandchild did not both exit in 2 seconds: event %v, error %v", event, err)
	}
}
