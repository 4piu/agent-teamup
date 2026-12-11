//go:build linux

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A terminal that never answers colour queries shows the first screen and takes keys at once.
func TestNoArgumentPTYSilentTerminalIsFast(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "teamup")
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	dir := t.TempDir()
	env := terminalMenuPTYEnv(dir)
	prepareMenuProject(t, binary, buildMenuCore(t, filepath.Dir(binary)), dir, env)
	master, slave, err := openLinuxPTY()
	if err != nil {
		t.Skipf("open PTY: %v", err)
	}
	defer master.Close()
	if err := unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Col: 80, Row: 24}); err != nil {
		_ = slave.Close()
		t.Fatalf("set PTY size to 80×24: %v", err)
	}
	command := exec.Command(binary)
	command.Dir = dir
	command.Env = append(env, "TERM=xterm-256color")
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	start := time.Now()
	if err := command.Start(); err != nil {
		_ = slave.Close()
		t.Fatalf("launch: %v", err)
	}
	_ = slave.Close()
	var output synchronizedOutput
	go func() { _, _ = io.Copy(&output, master) }()
	waitDone := make(chan error, 1)
	go func() { waitDone <- command.Wait() }()
	for !output.contains("[Room]") || !output.contains("Web page server") {
		if time.Since(start) > time.Second {
			_ = command.Process.Kill()
			t.Fatalf("no first frame within 1s\n%s", output.string())
		}
		time.Sleep(10 * time.Millisecond)
	}
	keyed := time.Now()
	_, _ = master.Write([]byte("q"))
	select {
	case <-waitDone:
	case <-time.After(time.Second):
		_ = command.Process.Kill()
		t.Fatalf("key had no effect within 1s of the first frame (%v)", time.Since(keyed))
	}
}

// Another command on a terminal that never answers finishes at once and asks nothing.
func TestHelpPTYSilentTerminalAsksNothing(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "teamup")
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	master, slave, err := openLinuxPTY()
	if err != nil {
		t.Skipf("open PTY: %v", err)
	}
	defer master.Close()
	dir := t.TempDir()
	command := exec.Command(binary, "help")
	command.Dir = dir
	command.Env = []string{"TERM=xterm-256color", "PATH=" + os.Getenv("PATH"), "HOME=" + dir}
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	start := time.Now()
	if err := command.Start(); err != nil {
		_ = slave.Close()
		t.Fatalf("launch: %v", err)
	}
	_ = slave.Close()
	var output synchronizedOutput
	go func() { _, _ = io.Copy(&output, master) }()
	waitDone := make(chan error, 1)
	go func() { waitDone <- command.Wait() }()
	select {
	case <-waitDone:
	case <-time.After(time.Second):
		_ = command.Process.Kill()
		t.Fatalf("help did not finish within 1s\n%s", output.string())
	}
	t.Logf("help took %v", time.Since(start))
	if output.contains("\x1b]11;?") || output.contains("\x1b[6n") {
		t.Fatalf("help asked the terminal a question\n%q", output.string())
	}
}
