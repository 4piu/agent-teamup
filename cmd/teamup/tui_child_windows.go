package main

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

func prepareTUIChild(child *exec.Cmd) {
	child.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}
}
