//go:build acceptance && linux

// Package tuifast holds the TUIFAST (AT-148) acceptance cases A-1 and A-2: the
// real `teamup` entry point, run with no arguments in a scratch project on a
// real pseudo-terminal. Env: TUIFAST_BINARY (the launcher under test).
package tuifast

import (
	"bytes"
	"fmt"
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

	"github.com/4piu/agent-teamup/testenv"
)

// TestMain keeps the host's harness endpoints (a coding harness's session
// identity and input socket, tmux) out of every subprocess the cases start.
func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	os.Exit(m.Run())
}

type session struct {
	t      *testing.T
	master *os.File
	cmd    *exec.Cmd
	start  time.Time
	mu     sync.Mutex
	buf    bytes.Buffer
	seen   []stamp
	done   chan struct{}
	exited chan struct{}
}

type stamp struct {
	at   time.Duration
	size int
}

func (s *session) snapshot() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// firstScreen is the first moment the output holds the first screen's own
// text, not just terminal escape sequences.
func (s *session) firstScreen(marker string, within time.Duration) (time.Duration, bool) {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		for _, st := range s.seen {
			if strings.Contains(s.buf.String()[:st.size], marker) {
				s.mu.Unlock()
				return st.at, true
			}
		}
		s.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	return 0, false
}

func scratchProject(t *testing.T, bin string) (project, home string) {
	t.Helper()
	root := t.TempDir()
	project, home = filepath.Join(root, "project"), filepath.Join(root, "home")
	for _, d := range []string{project, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bin, "init", project)
	cmd.Env = []string{"HOME=" + home, "TERM=dumb", "PATH=" + os.Getenv("PATH")}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture precondition: teamup init: %v\n%s", err, out)
	}
	return project, home
}

// start runs the entry on a PTY. answer, when non-empty, is the terminal's
// reply to the background query (OSC 11); the cursor-position query always
// gets a reply with it. A terminal with no answer sends nothing back.
func start(t *testing.T, bin, project, home, term, colorfgbg, answer string, args ...string) *session {
	t.Helper()
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("fixture precondition: open PTY: %v", err)
	}
	master := os.NewFile(uintptr(fd), "/dev/ptmx")
	t.Cleanup(func() { master.Close() })
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	index, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", index), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 40, Col: 120})
	cmd := exec.Command(bin, args...)
	cmd.Dir = project
	cmd.Env = []string{"HOME=" + home, "TERM=" + term, "PATH=" + os.Getenv("PATH")}
	if colorfgbg != "" {
		cmd.Env = append(cmd.Env, "COLORFGBG="+colorfgbg)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	s := &session{t: t, master: master, cmd: cmd, done: make(chan struct{}), exited: make(chan struct{})}
	s.start = time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatalf("fixture precondition: start %s: %v", bin, err)
	}
	_ = slave.Close()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	go func() { _ = cmd.Wait(); close(s.exited) }()
	go func() {
		chunk := make([]byte, 8192)
		answered11, answeredCPR := 0, 0
		for {
			n, err := master.Read(chunk)
			if n > 0 {
				s.mu.Lock()
				s.buf.Write(chunk[:n])
				s.seen = append(s.seen, stamp{time.Since(s.start), s.buf.Len()})
				all := s.buf.String()
				s.mu.Unlock()
				if answer != "" {
					if c := strings.Count(all, "\x1b]11;?"); c > answered11 {
						answered11 = c
						_, _ = master.WriteString("\x1b]11;" + answer + "\x1b\\")
					}
					if c := strings.Count(all, "\x1b[6n"); c > answeredCPR {
						answeredCPR = c
						_, _ = master.WriteString("\x1b[1;1R")
					}
				}
			}
			if err != nil {
				close(s.done)
				return
			}
		}
	}()
	return s
}

func (s *session) waitExit(within time.Duration) (time.Duration, bool) {
	select {
	case <-s.exited:
		return time.Since(s.start), true
	case <-time.After(within):
		return 0, false
	}
}

var escape = regexp.MustCompile("\x1b\\[[0-9;?]*[a-zA-Z]|\x1b\\][^\x1b\x07]*(\x07|\x1b\\\\)")

func plain(s string) string { return escape.ReplaceAllString(s, "") }

const firstScreenText = "What would you like to do?"

func binary(t *testing.T) string {
	t.Helper()
	bin := os.Getenv("TUIFAST_BINARY")
	if !filepath.IsAbs(bin) {
		t.Fatal("TUIFAST_BINARY must name the absolute launcher under test")
	}
	return bin
}

// colors lists the 256-colour foreground codes the screen drew.
func colors(output string) map[string]int {
	found := map[string]int{}
	for _, m := range regexp.MustCompile(`38;5;([0-9]+)`).FindAllStringSubmatch(output, -1) {
		found[m[1]]++
	}
	return found
}

// A-1 (U-1, U-2): a terminal that never answers colour queries. The first
// screen is drawn within 1 s of the start, and a key's effect (q quits) is
// seen within 1 s. At the base the first frame takes the library's 5 s wait.
func TestTUIFASTA1SilentTerminal(t *testing.T) {
	bin := binary(t)
	project, home := scratchProject(t, bin)
	s := start(t, bin, project, home, "xterm-256color", "", "")
	at, ok := s.firstScreen(firstScreenText, 15*time.Second)
	if !ok {
		t.Fatalf("the first screen never appeared\n%q", s.snapshot())
	}
	t.Logf("first screen after %v", at)
	if at > time.Second {
		t.Errorf("U-1/U-2: first screen after %v, want within 1 s of the start with a terminal that never answers", at)
	}
	keyed := time.Now()
	if _, err := s.master.WriteString("q"); err != nil {
		t.Fatal(err)
	}
	if _, exited := s.waitExit(5 * time.Second); !exited {
		t.Fatalf("the key q had no effect within 5 s\n%q", plain(s.snapshot()))
	}
	if took := time.Since(keyed); took > time.Second {
		t.Errorf("U-2: the key's effect took %v, want within 1 s", took)
	}
}

// A-2 (U-1): a terminal that answers OSC 11 with a light background within
// 10 ms gets the light variant of the adaptive colours; one that stays silent
// gets the dark variant (the base draws the same two sets).
func TestTUIFASTA2LightBackgroundAnswered(t *testing.T) {
	bin := binary(t)
	project, home := scratchProject(t, bin)
	light := start(t, bin, project, home, "xterm-256color", "", "rgb:ffff/ffff/ffff")
	if at, ok := light.firstScreen(firstScreenText, 15*time.Second); !ok {
		t.Fatalf("light: the first screen never appeared\n%q", light.snapshot())
	} else if at > time.Second {
		t.Errorf("light: first screen after %v, want within 1 s", at)
	}
	time.Sleep(300 * time.Millisecond)
	lightColors := colors(light.snapshot())
	dark := start(t, bin, project, home, "xterm-256color", "", "")
	if _, ok := dark.firstScreen(firstScreenText, 15*time.Second); !ok {
		t.Fatalf("dark: the first screen never appeared\n%q", dark.snapshot())
	}
	time.Sleep(300 * time.Millisecond)
	darkColors := colors(dark.snapshot())
	t.Logf("light colours %v, dark colours %v", lightColors, darkColors)
	// Light variant: dark text (232) and the mid greys (145, 213); dark variant: the 133 accent and no 232.
	for _, code := range []string{"232", "145", "213"} {
		if lightColors[code] == 0 {
			t.Errorf("light answer: colour 38;5;%s missing, so the light variant was not drawn", code)
		}
	}
	if darkColors["133"] == 0 || darkColors["232"] != 0 {
		t.Errorf("silent terminal: want the dark variant (133 present, 232 absent), got %v", darkColors)
	}
}

// A-5 (U-3): a command other than the bare terminal UI settles the background
// as dark without asking. `teamup help` on a terminal that never answers ends
// within 1 s, and nothing it writes holds a background or cursor-position query.
func TestTUIFASTA5HelpAsksNothing(t *testing.T) {
	bin := binary(t)
	project, home := scratchProject(t, bin)
	s := start(t, bin, project, home, "xterm-256color", "", "", "help")
	took, exited := s.waitExit(15 * time.Second)
	if !exited {
		t.Fatalf("teamup help did not end within 15 s\n%q", s.snapshot())
	}
	t.Logf("teamup help ended after %v", took)
	time.Sleep(100 * time.Millisecond)
	out := s.snapshot()
	if took > time.Second {
		t.Errorf("U-3: teamup help ended after %v, want within 1 s with a terminal that never answers", took)
	}
	for _, query := range []string{"\x1b]11;?", "\x1b[6n"} {
		if strings.Contains(out, query) {
			t.Errorf("U-3: teamup help wrote the terminal query %q\n%q", query, out)
		}
	}
	if !strings.Contains(plain(out), "teamup") {
		t.Errorf("fixture precondition: teamup help printed no help text\n%q", out)
	}
}
