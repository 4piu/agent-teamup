//go:build linux

package tuibackground

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func termEnv(string) func(string) string {
	return func(k string) string { return map[string]string{"TERM": "xterm-256color"}[k] }
}

// answerOSC11 replies to the colour query on a PTY master, as a terminal would.
func answerOSC11(master *os.File, reply string) {
	buf := make([]byte, 64)
	for {
		n, err := master.Read(buf)
		if err != nil {
			return
		}
		if string(buf[:n]) == "\x1b]11;?\x07" && reply != "" {
			_, _ = master.WriteString(reply)
		}
	}
}

func TestBackgroundQueryOnPTY(t *testing.T) {
	for _, c := range []struct {
		name, reply string
		dark        bool
		fast        bool
	}{
		{"light answer", "\x1b]11;rgb:ffff/ffff/ffff\x07", false, true},
		{"dark answer", "\x1b]11;rgb:0000/0000/0000\x07", true, true},
		{"no answer", "", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			master, slave, err := openLinuxPTY()
			if err != nil {
				t.Skipf("open PTY: %v", err)
			}
			defer master.Close()
			defer slave.Close()
			go answerOSC11(master, c.reply)
			start := time.Now()
			got := Dark(termEnv(""), slave, slave, backgroundWait)
			elapsed := time.Since(start)
			if got != c.dark {
				t.Fatalf("dark=%v want %v", got, c.dark)
			}
			if c.fast && elapsed > 150*time.Millisecond {
				t.Fatalf("answered query took %v", elapsed)
			}
			if elapsed > backgroundWait+250*time.Millisecond {
				t.Fatalf("query took %v, bound is %v", elapsed, backgroundWait)
			}
		})
	}
}

func openLinuxPTY() (*os.File, *os.File, error) {
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	master := os.NewFile(uintptr(masterFD), "/dev/ptmx")
	if err := unix.IoctlSetPointerInt(masterFD, unix.TIOCSPTLCK, 0); err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	index, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", index), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}
