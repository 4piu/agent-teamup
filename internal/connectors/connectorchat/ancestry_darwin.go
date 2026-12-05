package connectorchat

import "golang.org/x/sys/unix"

func processParent(process int) (int, bool) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", process)
	if err != nil || info.Proc.P_pid != int32(process) {
		return 0, false
	}
	return int(info.Eproc.Ppid), true
}
