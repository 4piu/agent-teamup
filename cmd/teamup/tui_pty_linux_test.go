//go:build linux

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type synchronizedOutput struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (output *synchronizedOutput) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()
	return output.buffer.Write(data)
}

func (output *synchronizedOutput) contains(text string) bool {
	output.mu.Lock()
	defer output.mu.Unlock()
	return bytes.Contains(output.buffer.Bytes(), []byte(text))
}

func (output *synchronizedOutput) string() string {
	output.mu.Lock()
	defer output.mu.Unlock()
	return output.buffer.String()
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
	if !output.contains("Initialise this folder") {
		t.Fatalf("TUI setup screen was never rendered\n%s", output.string())
	}
}

// These cases exercise the real launcher on an isolated Linux terminal.
func TestTerminalMenuSetupResizeAndMousePTY(t *testing.T) {
	bin := t.TempDir()
	launcher := filepath.Join(bin, "teamup")
	if output, err := exec.Command("go", "build", "-o", launcher, ".").CombinedOutput(); err != nil {
		t.Fatalf("build launcher: %v\n%s", err, output)
	}

	t.Run("T11_setup_start_and_resize", func(t *testing.T) {
		core := filepath.Join(bin, "teamup-core")
		if output, err := exec.Command("go", "build", "-o", core, "../teamup-core").CombinedOutput(); err != nil {
			t.Fatalf("build local core: %v\n%s", err, output)
		}
		dir := t.TempDir()
		env := terminalMenuPTYEnv(dir)
		t.Cleanup(func() {
			if _, err := os.Stat(filepath.Join(dir, ".teamup", "programs", "core", "teamup-core")); os.IsNotExist(err) {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, launcher, "stop", "--force")
			command.Dir, command.Env = dir, env
			if output, err := command.CombinedOutput(); err != nil {
				t.Errorf("stop scratch room: %v\n%s", err, output)
			}
		})

		pty := startTerminalMenuPTY(t, launcher, dir, env)
		pty.await(0, "initial setup checklist", "Not set up", "→ Initialise this folder", "· Install the core", "· Start the server")
		pty.confirm(pty.send("\r"), "init")
		pty.resumeSetup("→ Install the core")
		pty.await(pty.send("\r"), "core source chooser", "Another source")
		pty.await(pty.send("j\r"), "local core source form", "Local path, HTTPS URL, or release selector")
		pty.confirm(pty.send(core+"\r"), "install "+core)
		pty.resumeSetup("→ Connect coding tools")
		pty.await(pty.send("s"), "skip connecting coding tools", "→ Start the server")
		start := pty.send("\r")
		pty.confirm(start, "start")
		pty.resumeSetup("→ Open the Web UI")
		pty.await(pty.send("s"), "show the setup summary", "Setup summary")
		pty.await(pty.send("\r"), "return Home with the room running", "Stop the room")
		// An unchanged status line need not be repainted on return to Home.
		pty.await(start, "show the running status after starting the room", "● Running")

		pty.await(pty.send("\t"), "switch to the wide Agents tab", "[Agents]", "No agents yet.")
		from := pty.checkpoint()
		// With a foreground process group on the controlling terminal,
		// TIOCSWINSZ delivers SIGWINCH through the kernel.
		pty.resize(60, 20)
		pty.await(from, "redraw the same tab at 60×20", "‹ Agents ›")
		pty.quit()
	})

	t.Run("T12_no_mouse_reporting", func(t *testing.T) {
		dir := t.TempDir()
		pty := startTerminalMenuPTY(t, launcher, dir, terminalMenuPTYEnv(dir))
		pty.await(0, "first menu frame", "Initialise this folder")
		pty.quit()
		raw := pty.output.string()
		for _, mode := range []string{"1000", "1002", "1003", "1006"} {
			if strings.Contains(raw, "\x1b[?"+mode+"h") {
				t.Errorf("launcher enabled mouse reporting (CSI ? %s h)\n%q", mode, raw)
			}
		}
	})
}

func terminalMenuPTYEnv(dir string) []string {
	return []string{
		"TERM=dumb",
		"NO_COLOR=1",
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "config"),
		"XDG_DATA_HOME=" + filepath.Join(dir, "data"),
		"XDG_STATE_HOME=" + filepath.Join(dir, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
	}
}

type terminalMenuPTY struct {
	t        *testing.T
	master   *os.File
	output   synchronizedOutput
	wait     chan error
	readDone chan struct{}
}

func startTerminalMenuPTY(t *testing.T, binary, dir string, env []string) *terminalMenuPTY {
	t.Helper()
	master, slave, err := openLinuxPTY()
	if err != nil {
		t.Skipf("open PTY: %v", err)
	}
	defer slave.Close()
	t.Cleanup(func() { _ = master.Close() })
	pty := &terminalMenuPTY{
		t: t, master: master,
		wait: make(chan error, 1), readDone: make(chan struct{}),
	}
	pty.resize(120, 40)
	command := exec.Command(binary)
	command.Dir, command.Env = dir, env
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := command.Start(); err != nil {
		t.Fatalf("launch menu: %v", err)
	}
	go func() {
		_, _ = io.Copy(&pty.output, master)
		close(pty.readDone)
	}()
	go func() {
		pty.wait <- command.Wait()
		close(pty.wait)
	}()
	t.Cleanup(func() {
		select {
		case <-pty.wait:
		default:
			_ = command.Process.Kill()
			<-pty.wait
		}
		_ = master.Close()
		<-pty.readDone
	})
	return pty
}

func (pty *terminalMenuPTY) resize(width, height uint16) {
	pty.t.Helper()
	size := &unix.Winsize{Col: width, Row: height}
	if err := unix.IoctlSetWinsize(int(pty.master.Fd()), unix.TIOCSWINSZ, size); err != nil {
		pty.t.Fatalf("resize PTY to %d×%d: %v", width, height, err)
	}
}

func (pty *terminalMenuPTY) checkpoint() int {
	return len(pty.output.string())
}

func (pty *terminalMenuPTY) send(keys string) int {
	pty.t.Helper()
	from := pty.checkpoint()
	if _, err := io.WriteString(pty.master, keys); err != nil {
		pty.t.Fatalf("write PTY keys %q: %v", keys, err)
	}
	return from
}

var terminalControlSequence = regexp.MustCompile("\x1b" + `\[[0-?]*[ -/]*[@-~]`)

func (pty *terminalMenuPTY) await(from int, step string, words ...string) {
	pty.t.Helper()
	pty.awaitText(from, step, nil, words...)
}

func (pty *terminalMenuPTY) awaitText(from int, step string, normalize func(string) string, words ...string) {
	pty.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		text := terminalControlSequence.ReplaceAllString(pty.output.string()[from:], "")
		search := text
		if normalize != nil {
			search = normalize(text)
		}
		found := true
		for _, word := range words {
			if !strings.Contains(search, word) {
				found = false
				break
			}
		}
		if found {
			return
		}
		select {
		case err := <-pty.wait:
			pty.t.Fatalf("%s: launcher exited (%v), want %q in fresh PTY output\n%q", step, err, words, text)
		default:
		}
		if time.Now().After(deadline) {
			pty.t.Fatalf("%s: want %q in fresh PTY output\n%q", step, words, text)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (pty *terminalMenuPTY) confirm(from int, argv string) {
	pty.t.Helper()
	pty.await(from, "confirm command heading", "Confirm command")
	// A terminal line break can fall between or within argv words.
	removeWhitespace := func(text string) string {
		return strings.Join(strings.Fields(text), "")
	}
	pty.awaitText(from, "confirm command argv", removeWhitespace, removeWhitespace(argv))
	pty.await(pty.send("\r"), "command completed", "Completed successfully.")
}

func (pty *terminalMenuPTY) resumeSetup(next string) {
	pty.t.Helper()
	pty.await(pty.send("\r"), "return to checklist", next)
}

func (pty *terminalMenuPTY) quit() {
	pty.t.Helper()
	pty.send("q")
	select {
	case err := <-pty.wait:
		if err != nil {
			pty.t.Fatalf("q must exit 0: %v\n%q", err, pty.output.string())
		}
	case <-time.After(5 * time.Second):
		pty.t.Fatalf("q did not quit\n%q", pty.output.string())
	}
	select {
	case <-pty.readDone:
	case <-time.After(time.Second):
		pty.t.Fatal("PTY output reader did not drain after quit")
	}
}
