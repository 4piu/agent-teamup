package claude

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

// The app reads synchronous stdin. The host needs an overlapped writer to
// enforce the existing frame deadline and distinguish zero from partial writes.
func inputPipe(command *exec.Cmd) (io.WriteCloser, func(), error) {
	reader, writer, err := newInputPipe(false)
	if err != nil {
		return nil, func() {}, err
	}
	command.Stdin = reader
	return writer, func() { _ = reader.Close() }, nil
}

func newInputPipe(overlappedReader bool) (*os.File, *deadlinePipe, error) {
	name, err := windows.UTF16PtrFromString(`\\.\pipe\teamup-claude-input-` + rand.Text())
	if err != nil {
		return nil, nil, err
	}
	user, err := project.CurrentUserSID()
	if err != nil {
		return nil, nil, err
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.String() + ")")
	if err != nil {
		return nil, nil, err
	}
	security := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	writer, err := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_OUTBOUND|windows.FILE_FLAG_FIRST_PIPE_INSTANCE|windows.FILE_FLAG_OVERLAPPED, windows.PIPE_TYPE_MESSAGE|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, inputCapacity, 0, 0, &security)
	if err != nil {
		return nil, nil, err
	}
	flags := uint32(windows.SECURITY_SQOS_PRESENT | windows.SECURITY_IDENTIFICATION)

	var reader *os.File
	if overlappedReader {
		reader, err = os.OpenFile(windows.UTF16PtrToString(name), os.O_RDONLY|int(windows.O_FILE_FLAG_OVERLAPPED), 0)
	} else {
		var handle windows.Handle
		handle, err = windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, flags, 0)
		if err == nil {
			reader = os.NewFile(uintptr(handle), "claude-stdin-reader")
		}
	}
	if err != nil {
		_ = windows.CloseHandle(writer)
		return nil, nil, err
	}
	return reader, &deadlinePipe{handle: writer}, nil
}

// Pipe handles opened by CreateNamedPipe do not reliably support Go's poller.
// Wait for the operation's own event, including after cancellation.
const inputCapacity = 8192

type deadlinePipe struct {
	mu       sync.Mutex
	writing  sync.Mutex
	handle   windows.Handle
	deadline time.Time
	pending  *windows.Overlapped
	closed   bool
}

func (p *deadlinePipe) SetWriteDeadline(deadline time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.deadline = deadline
	return nil
}

func (p *deadlinePipe) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	if p.pending != nil {
		// Write owns the handle until the pending operation has completed.
		err := windows.CancelIoEx(p.handle, p.pending)
		if errors.Is(err, windows.ERROR_NOT_FOUND) {
			return nil
		}
		return err
	}
	return windows.CloseHandle(p.handle)
}

func (p *deadlinePipe) Write(frame []byte) (int, error) {
	p.writing.Lock()
	defer p.writing.Unlock()
	p.mu.Lock()
	deadline := p.deadline
	p.mu.Unlock()
	total := 0
	for len(frame) != 0 {
		timeout := uint32(windows.INFINITE)
		if !deadline.IsZero() {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return total, os.ErrDeadlineExceeded
			}
			timeout = uint32(min((remaining-1)/time.Millisecond+1, time.Duration(windows.INFINITE-1)))
		}
		// Keep each message within the pipe quota, so an interrupted message
		// contributes no bytes. The child reads the messages as a byte stream.
		chunk := frame[:min(len(frame), 4096)]
		count, err := p.writeMessage(chunk, timeout)
		total += count
		if err != nil {
			return total, err
		}
		if count != len(chunk) {
			return total, io.ErrShortWrite
		}
		frame = frame[count:]
	}
	return total, nil
}

func (p *deadlinePipe) writeMessage(frame []byte, timeout uint32) (int, error) {
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(event)
	operation := windows.Overlapped{HEvent: event}
	var pinned runtime.Pinner
	pinned.Pin(unsafe.SliceData(frame))
	pinned.Pin(&operation)
	defer pinned.Unpin()
	var count uint32
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return 0, os.ErrClosed
	}
	handle := p.handle
	if err = windows.WriteFile(handle, frame, &count, &operation); !errors.Is(err, windows.ERROR_IO_PENDING) {
		p.mu.Unlock()
		return int(count), err
	}
	p.pending = &operation
	p.mu.Unlock()

	status, waitErr := windows.WaitForSingleObject(event, timeout)
	if status != windows.WAIT_OBJECT_0 || waitErr != nil {
		_ = windows.CancelIoEx(handle, &operation)
	}
	err = windows.GetOverlappedResult(handle, &operation, &count, true)
	p.mu.Lock()
	p.pending = nil
	if p.closed {
		closeErr := windows.CloseHandle(handle)
		if errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
			err = os.ErrClosed
		}
		err = errors.Join(err, closeErr)
	}
	p.mu.Unlock()
	if errors.Is(err, windows.ERROR_OPERATION_ABORTED) && status == uint32(windows.WAIT_TIMEOUT) {
		err = os.ErrDeadlineExceeded
	}
	if waitErr != nil {
		err = errors.Join(waitErr, err)
	}
	return int(count), err
}
