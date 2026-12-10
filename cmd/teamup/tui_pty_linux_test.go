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

func buildMenuCore(t *testing.T, directory string) string {
	t.Helper()
	core := filepath.Join(directory, "teamup-core")
	if output, err := exec.Command("go", "build", "-o", core, "../teamup-core").CombinedOutput(); err != nil {
		t.Fatalf("build local core: %v\n%s", err, output)
	}
	return core
}

// Setup is exercised separately on the release route. The menu smoke starts
// from an initialized project with a verified core so it can open at once.
func prepareMenuProject(t *testing.T, launcher, core, dir string, env []string) {
	t.Helper()
	for _, args := range [][]string{{"init"}, {"install", core}} {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		command := exec.CommandContext(ctx, launcher, args...)
		command.Dir, command.Env = dir, env
		output, err := command.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("prepare project with %v: %v\n%s", args, err, output)
		}
	}
}

func runNoArgumentPTY(t *testing.T, binary, directory string) {
	t.Helper()
	env := terminalMenuPTYEnv(directory)
	prepareMenuProject(t, binary, buildMenuCore(t, filepath.Dir(binary)), directory, env)
	pty := startTerminalMenuPTY(t, binary, directory, env)
	pty.await(0, "open Home directly in a set-up folder", "Start the room")
	pty.quit()
}

// These cases exercise the real launcher on an isolated Linux terminal.
func TestTerminalMenuSetupResizeAndMousePTY(t *testing.T) {
	bin := t.TempDir()
	launcher := filepath.Join(bin, "teamup")
	if output, err := exec.Command("go", "build", "-o", launcher, ".").CombinedOutput(); err != nil {
		t.Fatalf("build launcher: %v\n%s", err, output)
	}

	core := buildMenuCore(t, bin)
	t.Run("start_room_and_resize", func(t *testing.T) {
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

		prepareMenuProject(t, launcher, core, dir, env)
		pty := startTerminalMenuPTY(t, launcher, dir, env)
		pty.await(0, "show Home with the room stopped", "Start the room")
		start := pty.send("s")
		pty.confirm(start, "start")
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

	t.Run("no_mouse_reporting", func(t *testing.T) {
		dir := t.TempDir()
		env := terminalMenuPTYEnv(dir)
		prepareMenuProject(t, launcher, core, dir, env)
		pty := startTerminalMenuPTY(t, launcher, dir, env)
		pty.await(0, "first menu frame", "Start the room")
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
