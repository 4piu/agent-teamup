package nativeprocess

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const jobHelperRole = "TEAMUP_TEST_WINDOWS_JOB_ROLE"

func TestWindowsJobEndsProcessTree(t *testing.T) {
	command := NewCommand(os.Args[0], "-test.run=^TestWindowsJobHelper$")
	command.Env = append(os.Environ(), jobHelperRole+"=app")
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Kill()
		_ = command.Wait()
	})
	handles := readJobProcesses(t, output)

	observer := LocalObserver()
	identity, err := observer.Capture(command.PID())
	if err != nil || !identity.Valid() {
		t.Fatalf("capture = %+v, %v", identity, err)
	}
	reused := identity
	reused.StartTicks++
	if absent, err := observer.Absent(reused); !absent || err != nil {
		t.Fatalf("different creation time: absent=%t, err=%v", absent, err)
	}
	if absent, err := observer.Absent(identity); absent || err != nil {
		t.Fatalf("live job: absent=%t, err=%v", absent, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	if err := command.Terminate(); err != nil {
		t.Fatal(err)
	}
	awaitJobExit(t, handles, deadline)
}

func TestWindowsJobEndsWhenOwnerIsKilled(t *testing.T) {
	owner := exec.Command(os.Args[0], "-test.run=^TestWindowsJobHelper$")
	owner.Env = append(os.Environ(), jobHelperRole+"=owner")
	output, err := owner.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = owner.Process.Kill()
		_ = owner.Wait()
	})
	handles := readJobProcesses(t, output)
	deadline := time.Now().Add(2 * time.Second)
	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	awaitJobExit(t, handles, deadline)
}

func readJobProcesses(t *testing.T, output io.Reader) []windows.Handle {
	t.Helper()
	type result struct {
		pids []int
		err  error
	}
	read := make(chan result, 1)
	go func() {
		lines := bufio.NewScanner(output)
		var pids []int
		for len(pids) < 3 && lines.Scan() {
			pid, err := strconv.Atoi(lines.Text())
			if err != nil {
				read <- result{err: err}
				return
			}
			pids = append(pids, pid)
		}
		read <- result{pids: pids, err: lines.Err()}
	}()
	var processes result
	select {
	case processes = <-read:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the app, child and grandchild")
	}
	if processes.err != nil || len(processes.pids) != 3 {
		t.Fatalf("process tree = %+v", processes)
	}
	var handles []windows.Handle
	for _, pid := range processes.pids {
		handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = windows.CloseHandle(handle) })
		handles = append(handles, handle)
	}
	return handles
}

func awaitJobExit(t *testing.T, handles []windows.Handle, deadline time.Time) {
	t.Helper()
	for i, handle := range handles {
		ms := max(0, time.Until(deadline).Milliseconds())
		result, err := windows.WaitForSingleObject(handle, uint32(ms))
		if err != nil || result != windows.WAIT_OBJECT_0 {
			t.Errorf("process %d did not exit within 2 s: wait=%d, error=%v", i, result, err)
		}
	}
}

func TestWindowsJobHelper(t *testing.T) {
	switch role := os.Getenv(jobHelperRole); role {
	case "owner":
		app := NewCommand(os.Args[0], "-test.run=^TestWindowsJobHelper$")
		app.Env = append(os.Environ(), jobHelperRole+"=app")
		app.Stdout = os.Stdout
		if err := app.Start(); err != nil {
			t.Fatal(err)
		}
		_ = app.Wait()
		os.Exit(0)
	case "app", "child", "grandchild":
		fmt.Println(os.Getpid())
		if role == "grandchild" {
			time.Sleep(30 * time.Second)
		} else {
			next := map[string]string{"app": "child", "child": "grandchild"}[role]
			child := exec.Command(os.Args[0], "-test.run=^TestWindowsJobHelper$")
			child.Env = append(os.Environ(), jobHelperRole+"="+next)
			child.Stdout = os.Stdout
			if err := child.Run(); err != nil {
				t.Fatal(err)
			}
		}
		os.Exit(0)
	}
}
