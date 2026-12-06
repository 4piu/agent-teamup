package coreinstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"golang.org/x/sys/windows"
)

func staleExternalConnectors(_ string, core string, upgraded time.Time) ([]staleConnector, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{}
	entry.Size = uint32(unsafe.Sizeof(entry))
	var stale []staleConnector
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(core)) {
			continue
		}
		connector, err := inspectConnector(entry.ProcessID, core, upgraded)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read process %d: %w", entry.ProcessID, err)
		}
		if connector != nil {
			stale = append(stale, *connector)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].PID < stale[j].PID })
	return stale, nil
}

func inspectConnector(pid uint32, core string, upgraded time.Time) (*staleConnector, error) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(process)
	ticks, err := localruntime.ProcessCreationTime(process)
	if err != nil {
		return nil, err
	}
	started := time.Unix(0, (int64(ticks)-116444736000000000)*100).UTC()
	if !started.Before(upgraded) {
		return nil, nil
	}
	// A command line is at most 32767 UTF-16 code units. The query returns
	// a UNICODE_STRING followed by the string, in caller-owned memory.
	buffer := make([]byte, 65536+int(unsafe.Sizeof(windows.NTUnicodeString{})))
	err = windows.NtQueryInformationProcess(process, windows.ProcessCommandLineInformation, unsafe.Pointer(&buffer[0]), uint32(len(buffer)), nil)
	if err != nil {
		if _, identityErr := localruntime.ProcessCreationTime(process); errors.Is(identityErr, os.ErrNotExist) {
			return nil, identityErr
		}
		return nil, err
	}
	line := (*windows.NTUnicodeString)(unsafe.Pointer(&buffer[0])).String()
	args, err := windows.DecomposeCommandLine(line)
	if err != nil {
		return nil, err
	}
	if !externalConnectorCommand(args, core) {
		return nil, nil
	}
	return &staleConnector{PID: int(pid), Started: started, Command: line}, nil
}
