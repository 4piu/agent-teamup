package plugins

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestDetachedClientStartsWithinWindowsJob(t *testing.T) {
	for _, test := range []struct {
		name      string
		breakaway uint32
		nested    bool
	}{
		{name: "breakaway refused"},
		{name: "breakaway permitted", breakaway: windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK},
		{name: "automatic breakaway", breakaway: windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK},
		{name: "breakaway stays in restrictive ancestor", breakaway: windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK, nested: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			job, err := windows.CreateJobObject(nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(job)
			limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
			limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | test.breakaway
			if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWindowsJobClientHelper$")
			command.Env = append(os.Environ(), "TEAMUP_TEST_WINDOWS_JOB_CLIENT=launch")
			if test.breakaway == 0 || test.nested {
				command.Env = append(command.Env, "TEAMUP_TEST_WINDOWS_JOB_CLIENT_RESTRICTED=1")
			}
			if test.breakaway != 0 {
				command.Env = append(command.Env, "TEAMUP_TEST_WINDOWS_JOB_CLIENT_BREAKAWAY=1")
			}
			input, err := command.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			var output bytes.Buffer
			command.Stdout, command.Stderr = &output, &output
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if command.ProcessState == nil {
					cancel()
					_ = command.Wait()
				}
			}()
			process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(command.Process.Pid))
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(process)
			if test.nested {
				outer, err := windows.CreateJobObject(nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer windows.CloseHandle(outer)
				if err := windows.AssignProcessToJobObject(outer, process); err != nil {
					t.Fatal(err)
				}
			}
			if err := windows.AssignProcessToJobObject(job, process); err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(input, "x"); err != nil {
				t.Fatal(err)
			}
			if err := command.Wait(); err != nil {
				t.Fatalf("detached launch: %v\n%s", err, &output)
			}
		})
	}
}

func TestWindowsJobClientHelper(t *testing.T) {
	switch os.Getenv("TEAMUP_TEST_WINDOWS_JOB_CLIENT") {
	case "child":
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
	case "launch":
		var ready [1]byte
		if _, err := io.ReadFull(os.Stdin, ready[:]); err != nil {
			t.Fatal(err)
		}
		command := exec.Command(os.Args[0], "-test.run=^TestWindowsJobClientHelper$")
		command.Env = append(os.Environ(), "TEAMUP_TEST_WINDOWS_JOB_CLIENT=child")
		command.SysProcAttr = &syscall.SysProcAttr{}
		input, err := command.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer input.Close()
		var output bytes.Buffer
		command.Stdout, command.Stderr = &output, &output
		jobBound, err := startDetachedClient(command)
		if err != nil {
			t.Fatalf("start child: %v", err)
		}
		defer func() {
			if command.ProcessState == nil {
				_ = input.Close()
				_ = command.Wait()
			}
		}()
		wantJobBound := os.Getenv("TEAMUP_TEST_WINDOWS_JOB_CLIENT_RESTRICTED") == "1"
		if jobBound != wantJobBound {
			t.Fatalf("job bound = %v, want %v", jobBound, wantJobBound)
		}
		wantFlags := uint32(windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP)
		if os.Getenv("TEAMUP_TEST_WINDOWS_JOB_CLIENT_BREAKAWAY") == "1" {
			wantFlags |= windows.CREATE_BREAKAWAY_FROM_JOB
		}
		if got := command.SysProcAttr.CreationFlags; got != wantFlags {
			t.Fatalf("creation flags = %#x, want %#x", got, wantFlags)
		}
		if err := input.Close(); err != nil {
			t.Fatal(err)
		}
		if err := command.Wait(); err != nil {
			t.Fatalf("wait for child: %v\n%s", err, &output)
		}
	default:
		t.Skip("subprocess helper")
	}
}
