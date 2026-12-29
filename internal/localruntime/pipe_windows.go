package localruntime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

const localNamedPipePrefix = "\\\\.\\pipe\\"

type pipeAddress string

func (a pipeAddress) Network() string { return "pipe" }
func (a pipeAddress) String() string  { return string(a) }

type pipeConnection struct {
	*os.File
	address     pipeAddress
	peerProcess ProcessIdentity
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

// PipePeerError means a local pipe opened but its server identity could not
// be verified. The connection was closed without writing to it.
type PipePeerError struct{ Err error }

func (e *PipePeerError) Error() string { return e.Err.Error() }
func (e *PipePeerError) Unwrap() error { return e.Err }

type pipeAccountReader func(uint32) (*windows.SID, error)

func DialVerified(ctx context.Context, address string) (net.Conn, error) {
	return dialVerified(ctx, address, processSID)
}

func dialVerified(ctx context.Context, address string, accountReader pipeAccountReader) (net.Conn, error) {
	if err := ValidateSocketPath(address); err != nil {
		return nil, err
	}
	connection, _, err := dialUserPipe(ctx, address, accountReader, "room pipe")
	return connection, err
}

// DialUserPipe opens a local named pipe and returns the server PID after
// verifying the server's account.
func DialUserPipe(ctx context.Context, address string) (net.Conn, uint32, error) {
	if err := validateLocalPipeName(address); err != nil {
		return nil, 0, err
	}
	return dialUserPipe(ctx, address, processSID, "pipe")
}

func dialUserPipe(ctx context.Context, address string, accountReader pipeAccountReader, label string) (net.Conn, uint32, error) {
	name, err := windows.UTF16PtrFromString(address)
	if err != nil {
		return nil, 0, err
	}
	retry := time.NewTicker(10 * time.Millisecond)
	defer retry.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			var pid uint32
			err = windows.GetNamedPipeServerProcessId(handle, &pid)
			if err == nil {
				err = verifyPipeAccount(pid, accountReader, label)
			}
			if err != nil {
				windows.CloseHandle(handle)
				return nil, 0, &PipePeerError{Err: err}
			}
			return &pipeConnection{File: os.NewFile(uintptr(handle), address), address: pipeAddress(address)}, pid, nil
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, 0, &os.PathError{Op: "dial", Path: address, Err: err}
		}
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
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

func verifyPipeAccount(pid uint32, readSID pipeAccountReader, label string) error {
	own, err := project.CurrentUserSID()
	if err != nil {
		return err
	}
	peer, err := readSID(pid)
	if err != nil {
		return err
	}
	if peer == nil || !peer.Equals(own) {
		return fmt.Errorf("local runtime: %s peer belongs to another account", label)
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
	label         string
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
	return listenUserPipe(path, accountReader, "room pipe")
}

// ListenUserPipe binds a local named pipe restricted to the current SID.
func ListenUserPipe(path string) (net.Listener, error) {
	if err := validateLocalPipeName(path); err != nil {
		return nil, err
	}
	return listenUserPipe(path, processSID, "pipe")
}

func validateLocalPipeName(path string) error {
	if !strings.HasPrefix(path, localNamedPipePrefix) || len(path) <= len(localNamedPipePrefix) || len(path) > 256 {
		return fmt.Errorf("local runtime: invalid local named pipe %q", path)
	}
	return nil
}

func listenUserPipe(path string, accountReader pipeAccountReader, label string) (net.Listener, error) {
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
	listener := &pipeListener{address: pipeAddress(path), name: name, closing: closing, security: security, accountReader: accountReader, label: label}
	handle, err := listener.instance(windows.FILE_FLAG_FIRST_PIPE_INSTANCE)
	if err != nil {
		_ = windows.CloseHandle(closing)
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PIPE_BUSY) {
		if label == "room pipe" {
			return nil, fmt.Errorf("local runtime: another process holds the room's pipe name %s", path)
		}
		return nil, fmt.Errorf("local runtime: another process holds the pipe name %s", path)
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
			err = verifyPipeAccount(pid, l.accountReader, l.label)
		}
		if err == nil {
			identity, _ := IdentifyProcess(int(pid))
			return &pipeConnection{File: os.NewFile(uintptr(handle), l.address.String()), address: l.address, peerProcess: identity}, nil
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

func AcceptedPeerProcess(connection net.Conn) ProcessIdentity {
	pipe, ok := connection.(*pipeConnection)
	if !ok {
		return ProcessIdentity{}
	}
	return pipe.peerProcess
}
