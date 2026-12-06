package coreinstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

var windowsCoreCopyName = regexp.MustCompile("(?i)^teamup-core-[0-9a-f]{16}\\.exe$")

func staleExternalConnectors(_ string, core string, upgraded time.Time) ([]staleConnector, error) {
	root := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(core))))
	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		return nil, err
	}
	locks, err := localruntime.ProjectLockDirectory("", binding.ProjectID)
	if err != nil {
		return nil, err
	}
	run := filepath.Join(filepath.Dir(filepath.Dir(locks)), "run", binding.ProjectID)
	return staleWindowsRunConnectors(run, upgraded, windows.OpenProcess)
}

type connectorProcessOpener func(access uint32, inherit bool, pid uint32) (windows.Handle, error)

func staleWindowsRunConnectors(run string, upgraded time.Time, openProcess connectorProcessOpener) ([]staleConnector, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{}
	entry.Size = uint32(unsafe.Sizeof(entry))
	var stale []staleConnector
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		name := windows.UTF16ToString(entry.ExeFile[:])
		if !windowsCoreCopyName.MatchString(name) {
			continue
		}
		connector, err := inspectConnector(entry.ProcessID, run, name, openProcess)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read process %d: %w", entry.ProcessID, err)
		}
		if connector != nil && connector.Started.Before(upgraded) {
			stale = append(stale, *connector)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].PID < stale[j].PID })
	return stale, nil
}

func inspectConnector(pid uint32, run, name string, openProcess connectorProcessOpener) (*staleConnector, error) {
	process, err := openProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, os.ErrPermission) {
		// A matching basename alone does not establish project ownership.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(process)
	path := make([]uint16, 32768)
	size := uint32(len(path))
	if err = windows.QueryFullProcessImageName(process, 0, &path[0], &size); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, nil
		}
		if _, identityErr := localruntime.ProcessCreationTime(process); errors.Is(identityErr, os.ErrNotExist) {
			return nil, identityErr
		}
		return nil, err
	}
	image := windows.UTF16ToString(path[:size])
	if !strings.EqualFold(image, filepath.Join(run, name)) {
		return nil, nil
	}
	ticks, err := localruntime.ProcessCreationTime(process)
	if err != nil {
		return nil, err
	}
	started := time.Unix(0, (int64(ticks)-116444736000000000)*100).UTC()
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
	if len(args) == 0 || !strings.EqualFold(filepath.Clean(args[0]), image) {
		return nil, nil
	}
	args[0] = image
	if !externalConnectorCommand(args, image) {
		return nil, nil
	}
	return &staleConnector{PID: int(pid), Started: started, Command: line}, nil
}
