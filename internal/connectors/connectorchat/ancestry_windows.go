package connectorchat

import (
	"os"
	"path/filepath"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"golang.org/x/sys/windows"
)

type processIdentity struct {
	pid   int
	start uint64
}

func readProcessIdentity(pid int) (processIdentity, bool) {
	start, err := localruntime.ProcessStartTicks(pid)
	return processIdentity{pid: pid, start: start}, err == nil
}

func parentIdentity(child processIdentity) (processIdentity, bool) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return processIdentity{}, false
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if int(entry.ProcessID) != child.pid {
			continue
		}
		parent, ok := readProcessIdentity(int(entry.ParentProcessID))
		if !ok || parent.pid == child.pid || parent.start >= child.start {
			return processIdentity{}, false
		}
		current, ok := readProcessIdentity(child.pid)
		return parent, ok && current == child
	}
	return processIdentity{}, false
}

// ProcessDescendsFrom reports whether process is ancestor itself or has it in its parent chain.
func ProcessDescendsFrom(process, ancestor int) bool {
	current, ok := readProcessIdentity(process)
	for steps := 0; steps < 256 && ok; steps++ {
		if current.pid == ancestor {
			return true
		}
		current, ok = parentIdentity(current)
	}
	return false
}

func connectorParentIdentity() (processIdentity, bool) {
	child, ok := readProcessIdentity(os.Getpid())
	if !ok {
		return processIdentity{}, false
	}
	return parentIdentity(child)
}

func processProgram(process processIdentity) (string, bool) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(process.pid))
	if err != nil {
		return "", false
	}
	defer windows.CloseHandle(handle)
	start, err := localruntime.ProcessCreationTime(handle)
	if err != nil || start != process.start {
		return "", false
	}
	path := make([]uint16, 32768)
	size := uint32(len(path))
	err = windows.QueryFullProcessImageName(handle, 0, &path[0], &size)
	return windows.UTF16ToString(path[:size]), err == nil
}

func isLauncherProgram(program string) bool {
	launcher := os.Getenv("TEAMUP_MANAGER_EXECUTABLE")
	if !filepath.IsAbs(launcher) {
		return false
	}
	expected, err := os.Stat(launcher)
	if err != nil {
		return false
	}
	actual, err := os.Stat(program)
	return err == nil && os.SameFile(expected, actual)
}

// ConnectorParentProgram returns the parent's image after a verified Teamup
// launcher hop, if present.
func ConnectorParentProgram() (string, bool) {
	parent, ok := connectorParentIdentity()
	if !ok {
		return "", false
	}
	program, ok := processProgram(parent)
	if ok && isLauncherProgram(program) {
		parent, ok = parentIdentity(parent)
		if !ok {
			return "", false
		}
		return processProgram(parent)
	}
	return program, ok
}

// BridgeParentMatches accepts the native app itself or the app behind the
// Teamup launcher hop.
func BridgeParentMatches(pid int) bool {
	parent, ok := connectorParentIdentity()
	if !ok {
		return false
	}
	if parent.pid == pid {
		return true
	}
	program, ok := processProgram(parent)
	if !ok || !isLauncherProgram(program) {
		return false
	}
	grandparent, ok := parentIdentity(parent)
	return ok && grandparent.pid == pid
}
