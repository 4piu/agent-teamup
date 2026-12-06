package nativeprocess

import "syscall"

func (command *Command) Start() error {
	if command.groupProbe {
		return command.startGroupProbe()
	}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := command.Cmd.Start(); err != nil {
		return err
	}
	command.appPID = command.Process.Pid
	return nil
}
