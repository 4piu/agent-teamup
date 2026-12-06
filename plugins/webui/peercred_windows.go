package webui

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// dialVerifiedCore authenticates the named-pipe server before HTTP can write.
func dialVerifiedCore(ctx context.Context, name string) (net.Conn, error) {
	return dialCoreWithPeerSID(ctx, name, readCorePeerSID)
}

func dialCoreWithPeerSID(ctx context.Context, name string, readSID func(windows.Handle) (*windows.SID, error)) (net.Conn, error) {
	conn, err := winio.DialPipeContext(ctx, name)
	if err != nil {
		return nil, &net.OpError{Op: "dial", Net: "pipe", Err: err}
	}
	if err := verifyCorePipePeer(conn, readSID); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func verifyCorePipePeer(conn net.Conn, readSID func(windows.Handle) (*windows.SID, error)) error {
	pipe, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("Teamup core connection is not a named pipe")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return fmt.Errorf("inspect current process token: %w", err)
	}
	sid, err := readSID(windows.Handle(pipe.Fd()))
	if err != nil {
		return fmt.Errorf("inspect Teamup core peer credentials: %w", err)
	}
	if sid == nil || !sid.Equals(user.User.Sid) {
		return errors.New("Teamup core peer SID does not match the current account")
	}
	return nil
}

func readCorePeerSID(handle windows.Handle) (*windows.SID, error) {
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(handle, &pid); err != nil {
		return nil, err
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return nil, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	return user.User.Sid, nil
}
