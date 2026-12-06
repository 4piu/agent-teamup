package localruntime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

type pipeAddress string

func (a pipeAddress) Network() string { return "pipe" }
func (a pipeAddress) String() string  { return string(a) }

type pipeConnection struct {
	*os.File
	address pipeAddress
}

func (c *pipeConnection) LocalAddr() net.Addr  { return c.address }
func (c *pipeConnection) RemoteAddr() net.Addr { return c.address }

func (c *pipeConnection) Read(buffer []byte) (int, error) {
	n, err := c.File.Read(buffer)
	return n, c.deadlineError("read", err)
}

func (c *pipeConnection) Write(buffer []byte) (int, error) {
	n, err := c.File.Write(buffer)
	return n, c.deadlineError("write", err)
}

func (c *pipeConnection) deadlineError(op string, err error) error {
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		return err
	}
	// net/http checks the error directly to distinguish interrupted
	// background reads from a closed connection.
	return &net.OpError{Op: op, Net: c.address.Network(), Addr: c.address, Err: os.ErrDeadlineExceeded}
}

type pipeAccountReader func(uint32) (*windows.SID, error)

func DialVerified(ctx context.Context, address string) (net.Conn, error) {
	return dialVerified(ctx, address, processSID)
}

func dialVerified(ctx context.Context, address string, accountReader pipeAccountReader) (net.Conn, error) {
	if err := ValidateSocketPath(address); err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(address)
	if err != nil {
		return nil, err
	}
	retry := time.NewTicker(10 * time.Millisecond)
	defer retry.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			var pid uint32
			err = windows.GetNamedPipeServerProcessId(handle, &pid)
			if err == nil {
				err = verifyPipeAccount(pid, accountReader)
			}
			if err != nil {
				windows.CloseHandle(handle)
				return nil, err
			}
			return &pipeConnection{File: os.NewFile(uintptr(handle), address), address: pipeAddress(address)}, nil
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, &os.PathError{Op: "dial", Path: address, Err: err}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-retry.C:
		}
	}
}

func processSID(pid uint32) (*windows.SID, error) {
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

func verifyPipeAccount(pid uint32, readSID pipeAccountReader) error {
	own, err := project.CurrentUserSID()
	if err != nil {
		return err
	}
	peer, err := readSID(pid)
	if err != nil {
		return err
	}
	if peer == nil || !peer.Equals(own) {
		return errors.New("local runtime: room pipe peer belongs to another account")
	}
	return nil
}

type pipeListener struct {
	address       pipeAddress
	name          *uint16
	accept        sync.Mutex
	mu            sync.Mutex
	pending       windows.Handle
	closing       windows.Handle
	security      windows.SecurityAttributes
	accountReader pipeAccountReader
	active        bool
	closed        bool
}

// ListenPipe binds the first instance while its caller holds the lifecycle lock.
func ListenPipe(projectID, path string) (net.Listener, error) {
	return listenPipe(projectID, path, processSID)
}

func listenPipe(projectID, path string, accountReader pipeAccountReader) (net.Listener, error) {
	if err := ValidateEndpoint(projectID, 0, path); err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sid, err := project.CurrentUserSID()
	if err != nil {
		return nil, err
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + sid.String() + ")")
	if err != nil {
		return nil, err
	}
	security := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	closing, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	listener := &pipeListener{address: pipeAddress(path), name: name, closing: closing, security: security, accountReader: accountReader}
	handle, err := listener.instance(windows.FILE_FLAG_FIRST_PIPE_INSTANCE)
	if err != nil {
		_ = windows.CloseHandle(closing)
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PIPE_BUSY) {
		return nil, fmt.Errorf("local runtime: another process holds the room's pipe name %s", path)
	}
	if err != nil {
		return nil, err
	}
	listener.pending = handle
	return listener, nil
}

func (l *pipeListener) instance(flags uint32) (windows.Handle, error) {
	return windows.CreateNamedPipe(l.name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|flags, windows.PIPE_REJECT_REMOTE_CLIENTS, windows.PIPE_UNLIMITED_INSTANCES, 64<<10, 64<<10, 0, &l.security)
}

func (l *pipeListener) Addr() net.Addr { return l.address }

func (l *pipeListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	if l.active {
		return windows.SetEvent(l.closing)
	}
	return errors.Join(windows.CloseHandle(l.pending), windows.CloseHandle(l.closing))
}

func (l *pipeListener) Accept() (net.Conn, error) {
	l.accept.Lock()
	defer l.accept.Unlock()
	for {
		handle, err := l.acceptPipe()
		if errors.Is(err, windows.ERROR_NO_DATA) || errors.Is(err, windows.ERROR_BROKEN_PIPE) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var pid uint32
		err = windows.GetNamedPipeClientProcessId(handle, &pid)
		if err == nil {
			err = verifyPipeAccount(pid, l.accountReader)
		}
		if err == nil {
			return &pipeConnection{File: os.NewFile(uintptr(handle), l.address.String()), address: l.address}, nil
		}
		windows.CloseHandle(handle)
	}
}

func (l *pipeListener) acceptPipe() (windows.Handle, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return 0, net.ErrClosed
	}
	handle := l.pending
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		l.mu.Unlock()
		return 0, err
	}
	defer windows.CloseHandle(event)
	l.active = true
	overlap := windows.Overlapped{HEvent: event}
	err = windows.ConnectNamedPipe(handle, &overlap)
	l.mu.Unlock()
	if errors.Is(err, windows.ERROR_IO_PENDING) {
		signaled, waitErr := windows.WaitForMultipleObjects([]windows.Handle{event, l.closing}, false, windows.INFINITE)
		if waitErr != nil || signaled != windows.WAIT_OBJECT_0 {
			_ = windows.CancelIoEx(handle, &overlap)
		}
		var transferred uint32
		err = windows.GetOverlappedResult(handle, &overlap, &transferred, true)
		if waitErr != nil {
			err = waitErr
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active = false
	if l.closed {
		_ = windows.CloseHandle(handle)
		_ = windows.CloseHandle(l.closing)
		return 0, net.ErrClosed
	}
	if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		_ = windows.DisconnectNamedPipe(handle)
		return 0, err
	}
	next, err := l.instance(0)
	if err != nil {
		_ = windows.DisconnectNamedPipe(handle)
		return 0, err
	}
	l.pending = next
	return handle, nil
}
