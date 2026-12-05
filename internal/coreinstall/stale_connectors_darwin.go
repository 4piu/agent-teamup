package coreinstall

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func staleExternalConnectors(_ string, core string, upgraded time.Time) ([]staleConnector, error) {
	processes, err := unix.SysctlKinfoProcSlice("kern.proc.uid", os.Geteuid())
	if err != nil {
		return nil, fmt.Errorf("read Darwin process table: %w", err)
	}
	var stale []staleConnector
	for _, process := range processes {
		pid := int(process.Proc.P_pid)
		name, _, _ := bytes.Cut(process.Proc.P_comm[:], []byte{0})
		start := process.Proc.P_starttime
		started := time.Unix(start.Sec, int64(start.Usec)*1000).UTC()
		if pid <= 0 || string(name) != filepath.Base(core) || !started.Before(upgraded) {
			continue
		}
		raw, err := unix.SysctlRaw("kern.procargs2", pid)
		if err != nil {
			// The process can exit between the table and argv reads.
			if current, lookupErr := unix.SysctlKinfoProc("kern.proc.pid", pid); errors.Is(lookupErr, unix.EIO) ||
				(lookupErr == nil && (current.Proc.P_starttime != start || current.Proc.P_stat == 5)) {
				continue
			}
			return nil, fmt.Errorf("read argv for pid %d: %w", pid, err)
		}
		args, err := darwinProcessArgs(raw)
		if err != nil {
			return nil, fmt.Errorf("decode argv for pid %d: %w", pid, err)
		}
		if externalConnectorCommand(args, core) {
			stale = append(stale, staleConnector{PID: pid, Started: started, Command: strings.Join(args, " ")})
		}
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].PID < stale[j].PID })
	return stale, nil
}

// kern.procargs2 packs a native argc, executable path, NUL padding, then
// argc NUL-terminated argv strings. Ignore everything after argv.
func darwinProcessArgs(raw []byte) ([]string, error) {
	invalid := errors.New("invalid kern.procargs2 data")
	if len(raw) < 4 {
		return nil, invalid
	}
	argc := int(binary.NativeEndian.Uint32(raw[:4]))
	_, args, found := bytes.Cut(raw[4:], []byte{0})
	args = bytes.TrimLeft(args, "\x00")
	if !found || argc <= 0 || argc > len(args) {
		return nil, invalid
	}
	result := make([]string, 0, argc)
	for range argc {
		arg, rest, found := bytes.Cut(args, []byte{0})
		if !found {
			return nil, invalid
		}
		result = append(result, string(arg))
		args = rest
	}
	return result, nil
}
