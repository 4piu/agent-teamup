package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

const roomJobTestLaunch = "TEAMUP_TEST_ROOM_JOB_LAUNCH"

func TestWindowsRoomStartJobNotice(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if err := project.MakePrivateDirectory(root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCALAPPDATA", root)
	launcher := filepath.Join(root, "teamup.exe")
	coreSource := filepath.Join(root, "teamup-core.exe")
	for path, pkg := range map[string]string{launcher: ".", coreSource: "../teamup-core"} {
		if output, err := exec.Command("go", "build", "-o", path, pkg).CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", pkg, err, output)
		}
	}

	for _, test := range []struct {
		name     string
		job      bool
		limits   uint32
		command  string
		wantNote bool
	}{
		{name: "no job", command: "start"},
		{name: "restrictive job", job: true, command: "start", wantNote: true},
		{name: "breakaway allowed", job: true, limits: windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK, command: "start"},
		{name: "nested job inside restrictive ancestor", job: true, command: "setup", wantNote: true},
		{name: "on-demand start stays quiet", job: true, command: "ensure"},
	} {
		t.Run(test.name, func(t *testing.T) {
			room := filepath.Join(root, strings.ReplaceAll(test.name, " ", "-"))
			if err := project.MakePrivateDirectory(room); err != nil {
				t.Fatal(err)
			}
			run := func(args ...string) string {
				t.Helper()
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				command := exec.CommandContext(ctx, launcher, args...)
				command.Dir = room
				output, err := command.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %v\n%s", args, err, output)
				}
				return string(output)
			}
			run("init")
			run("install", coreSource)
			t.Cleanup(func() { run("stop") })

			core := corePath(room)
			argv := []string{core, "start"}
			switch test.command {
			case "setup":
				// Setup invokes the launcher, which adds a breakaway-enabled inner
				// job for the core. The outer test job still forbids breakaway.
				argv = []string{launcher, "setup", "--plugins", "none", "--connect", "none", "--yes"}
			case "ensure":
				argv = []string{core, "server", "ensure", "--json"}
			}
			output := runWindowsRoomInJob(t, room, argv, test.job, test.limits)
			const notice = "The room stops when the program that started this command ends, because Windows keeps them together here.\n"
			want := "Room running.\n"
			if test.wantNote {
				want = notice + want
			}
			switch test.command {
			case "setup":
				if !strings.HasSuffix(output, "✓ Start the room\n"+want) || strings.Count(output, notice) != 1 {
					t.Fatalf("setup output = %q, want one notice immediately before the room line", output)
				}
			case "ensure":
				if !json.Valid([]byte(output)) || strings.Contains(output, notice) {
					t.Fatalf("ensure output = %q, want plain status JSON", output)
				}
			default:
				if output != want {
					t.Fatalf("start output = %q, want %q", output, want)
				}
			}

			var status struct {
				PID   uint32 `json:"pid"`
				State string `json:"state"`
			}
			if err := json.Unmarshal([]byte(run("status", "--json")), &status); err != nil {
				t.Fatal(err)
			}
			if status.State != "running" || status.PID == 0 {
				t.Fatalf("room state after launch = %+v", status)
			}
			process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, status.PID)
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(process)
			isProcessInJob := windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")
			var bound int32
			if ok, _, err := isProcessInJob.Call(uintptr(process), 0, uintptr(unsafe.Pointer(&bound))); ok == 0 {
				t.Fatal(err)
			}
			wantBound := test.job && test.limits == 0
			if (bound != 0) != wantBound {
				t.Fatalf("room in job = %t, want %t", bound != 0, wantBound)
			}
		})
	}
}

func runWindowsRoomInJob(t *testing.T, room string, argv []string, inJob bool, flags uint32) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	helperArgs := append([]string{"-test.run=^TestWindowsRoomJobLauncher$", "--"}, argv...)
	command := exec.CommandContext(ctx, os.Args[0], helperArgs...)
	command.Dir = room
	command.Env = append(os.Environ(), roomJobTestLaunch+"=1")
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
	if inJob {
		job, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = windows.CloseHandle(job) })
		limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
		limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | flags
		if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
			t.Fatal(err)
		}
		process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(command.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(process)
		if err := windows.AssignProcessToJobObject(job, process); err != nil {
			t.Fatal(err)
		}
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("room launch: %v\n%s", err, &output)
	}
	return output.String()
}

func TestWindowsRoomJobLauncher(t *testing.T) {
	if os.Getenv(roomJobTestLaunch) != "1" {
		t.Skip("subprocess helper")
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[3], os.Args[4:]...)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}
