package parentexit

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestDarwinChildExitsWhenParentIsKilled(t *testing.T) {
	switch os.Getenv("TEAMUP_TEST_PARENT_EXIT") {
	case "parent":
		command := parentExitHelper("child")
		command.Stdout = os.Stdout
		command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		pipe, err := Attach(command)
		if err != nil {
			t.Fatal(err)
		}
		defer pipe.Close()
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		pipe.Started()
		if err := command.Wait(); err != nil {
			t.Fatal(err)
		}
		return
	case "child":
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		watched, stop, err := Notify(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
		fmt.Fprintln(os.Stdout, "ready")
		<-watched.Done()
		if ctx.Err() != nil {
			t.Fatal("parent pipe did not close")
		}
		fmt.Fprintln(os.Stdout, "exiting on EOF")
		return
	}
	command := parentExitHelper("parent")
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	command.Stdout = write
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	_ = write.Close()
	if err := read.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(read)
	if !scanner.Scan() || scanner.Text() != "ready" {
		t.Fatalf("child did not start: %q (%v)", scanner.Text(), scanner.Err())
	}
	if err := read.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if !scanner.Scan() || scanner.Text() != "exiting on EOF" {
		t.Fatalf("child did not get EOF within 2s: %q (%v)", scanner.Text(), scanner.Err())
	}
	// The helper still owns the stdout writer until it exits.
	for scanner.Scan() {
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("child did not exit within 2s: %v", err)
	}
}

func parentExitHelper(role string) *exec.Cmd {
	command := exec.Command(os.Args[0], "-test.run=^TestDarwinChildExitsWhenParentIsKilled$")
	command.Env = append(os.Environ(), "TEAMUP_TEST_PARENT_EXIT="+role)
	return command
}
