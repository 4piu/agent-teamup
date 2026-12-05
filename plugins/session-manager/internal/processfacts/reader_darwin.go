package processfacts

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
	"golang.org/x/sys/unix"
)

// DarwinReader reads current-user processes and their executable and arguments.
type DarwinReader struct{}

func (DarwinReader) Read() ([]rawProcess, int, time.Time, uint64, error) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, 0, time.Time{}, 0, err
	}
	uid := uint32(os.Getuid())
	rows := make([]rawProcess, 0, len(processes))
	unreadable := 0
	for _, process := range processes {
		pid := int(process.Proc.P_pid)
		if pid <= 0 || process.Eproc.Pcred.P_ruid != uid {
			continue
		}
		start := nativeprocess.DarwinStartTicks(process.Proc.P_starttime)
		if start == 0 {
			unreadable++
			continue
		}
		data, err := unix.SysctlRaw("kern.procargs2", pid)
		if err != nil {
			unreadable++
			continue
		}
		exe, argv, err := darwinExecutableAndArgs(data)
		if err != nil {
			unreadable++
			continue
		}
		canonical, _ := CanonicalExecutable(exe)
		rows = append(rows, rawProcess{pid: pid, ppid: int(process.Eproc.Ppid), start: start, exe: canonical, argv: argv})
	}
	// The kernel timestamps are absolute microseconds, rather than ticks
	// relative to boot as in Linux.
	return rows, unreadable, time.Unix(0, 0).UTC(), 1000000, nil
}

func darwinExecutableAndArgs(data []byte) (string, string, error) {
	malformed := errors.New("invalid kern.procargs2 record")
	if len(data) < 4 {
		return "", "", malformed
	}
	argc := int(binary.NativeEndian.Uint32(data[:4]))
	exe, args, ok := bytes.Cut(data[4:], []byte{0})
	if !ok || len(exe) == 0 || argc > len(args) {
		return "", "", malformed
	}
	args = bytes.TrimLeft(args, "\x00")
	argv := make([]string, 0, argc)
	for range argc {
		var arg []byte
		arg, args, ok = bytes.Cut(args, []byte{0})
		if !ok {
			return "", "", malformed
		}
		argv = append(argv, string(arg))
	}
	return string(exe), strings.Join(argv, " "), nil
}
