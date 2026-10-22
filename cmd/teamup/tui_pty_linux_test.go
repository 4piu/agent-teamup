//go:build linux

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type synchronizedOutput struct {
	mu sync.Mutex
	bytes.Buffer
}

func (output *synchronizedOutput) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	return output.Buffer.Write(data)
}

func (output *synchronizedOutput) contains(text string) bool {
	output.mu.Lock()
	defer output.mu.Unlock()
	return bytes.Contains(output.Bytes(), []byte(text))
}

func (output *synchronizedOutput) string() string {
	output.mu.Lock()
	defer output.mu.Unlock()
	return output.String()
}

func openLinuxPTY() (*os.File, *os.File, error) {
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	master := os.NewFile(uintptr(masterFD), "/dev/ptmx")
	fail := func(err error) (*os.File, *os.File, error) {
		_ = master.Close()
		return nil, nil, err
	}
	if err := unix.IoctlSetPointerInt(masterFD, unix.TIOCSPTLCK, 0); err != nil {
		return fail(err)
	}
	index, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
	if err != nil {
		return fail(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", index), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return fail(err)
	}
	return master, slave, nil
}

func runNoArgumentPTY(t *testing.T, binary, directory string) {
	t.Helper()
	master, slave, err := openLinuxPTY()
	if err != nil {
		t.Skipf("open PTY: %v", err)
	}
	defer master.Close()
	command := exec.Command(binary)
	command.Dir = directory
	// A terminal type other than dumb makes the TUI ask the terminal for its
	// colours and cursor position, and nothing here answers. Pin the child's
	// environment so the parent's TERM cannot change the result.
	command.Env = []string{"TERM=dumb", "PATH=" + os.Getenv("PATH"), "HOME=" + directory}
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := command.Start(); err != nil {
		_ = slave.Close()
		t.Fatalf("PTY launch: %v", err)
	}
	_ = slave.Close()

	var output synchronizedOutput
	readDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(&output, master)
		close(readDone)
	}()
	waitDone := make(chan error, 1)
	go func() { waitDone <- command.Wait() }()
	if _, err := master.Write([]byte("q")); err != nil {
		t.Fatalf("write PTY input: %v", err)
	}

	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("PTY launch: %v\n%s", err, output.string())
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("TUI did not exit after PTY input\n%s", output.string())
	}
	_ = master.Close()
	select {
	case <-readDone:
	case <-time.After(time.Second):
		t.Fatal("PTY output reader did not stop")
	}
	if !output.contains("Setup guide") {
		t.Fatalf("TUI setup screen was never rendered\n%s", output.string())
	}
}
