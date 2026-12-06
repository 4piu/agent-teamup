package parentexit

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/project"

	"golang.org/x/sys/windows"
)

const environment = "TEAMUP_PARENT_PIPE_FD"

func WithoutMarker(command *exec.Cmd) []string {
	return slices.DeleteFunc(command.Environ(), func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.EqualFold(key, environment)
	})
}

func Inherit(command *exec.Cmd, file *os.File, key string) error {
	handle := windows.Handle(file.Fd())
	if err := windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		return err
	}
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	command.SysProcAttr.AdditionalInheritedHandles = append(command.SysProcAttr.AdditionalInheritedHandles, syscall.Handle(handle))
	command.Env = append(command.Environ(), key+"="+strconv.FormatUint(uint64(handle), 10))
	return nil
}

func ReadInherited(value, name string) (*os.File, error) {
	number, err := strconv.ParseUint(value, 10, strconv.IntSize)
	if err != nil || number == 0 {
		return nil, errors.New("invalid inherited pipe handle")
	}
	handle := windows.Handle(number)
	kind, err := windows.GetFileType(handle)
	if err != nil || kind != windows.FILE_TYPE_PIPE {
		return nil, errors.New("inherited handle is not a pipe")
	}
	if err := windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), name), nil
}

func Attach(command *exec.Cmd) (*Pipe, error) {
	reader, writer, err := lifetimePipe()
	if err != nil {
		return nil, fmt.Errorf("create parent-exit pipe: %w", err)
	}
	command.Env = WithoutMarker(command)
	if err := Inherit(command, reader, environment); err != nil {
		reader.Close()
		writer.Close()
		return nil, err
	}
	return &Pipe{reader: reader, writer: writer}, nil
}

func Notify(ctx context.Context) (context.Context, func(), error) {
	value, present := os.LookupEnv(environment)
	if !present {
		return ctx, func() {}, nil
	}
	if err := os.Unsetenv(environment); err != nil {
		return nil, nil, err
	}
	file, err := ReadInherited(value, "parent-exit")
	if err != nil {
		return nil, nil, err
	}
	var iosb windows.IO_STATUS_BLOCK
	var access uint32
	const fileAccessInformation = 8
	if err := windows.NtQueryInformationFile(windows.Handle(file.Fd()), &iosb, (*byte)(unsafe.Pointer(&access)), uint32(unsafe.Sizeof(access)), fileAccessInformation); err != nil || access&windows.FILE_READ_DATA == 0 {
		_ = file.Close()
		return nil, nil, errors.New("parent-exit pipe handle is not a read end")
	}
	watched, cancel := context.WithCancel(ctx)
	go func() {
		defer file.Close()
		_, err := io.Copy(io.Discard, file)
		if err == nil || errors.Is(err, windows.ERROR_BROKEN_PIPE) {
			cancel()
		}
	}()
	return watched, func() { cancel(); _ = file.Close() }, nil
}

// An overlapped reader lets the child stop watching without waiting for its
// still-running parent to close the writer.
func lifetimePipe() (*os.File, *os.File, error) {
	name, err := windows.UTF16PtrFromString(`\\.\pipe\teamup-parent-` + rand.Text())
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
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	reader, err := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_INBOUND|windows.FILE_FLAG_FIRST_PIPE_INSTANCE|windows.FILE_FLAG_OVERLAPPED, windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 0, 4096, 0, &attributes)
	if err != nil {
		return nil, nil, err
	}
	writer, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		_ = windows.CloseHandle(reader)
		return nil, nil, err
	}
	return os.NewFile(uintptr(reader), "parent-exit-reader"), os.NewFile(uintptr(writer), "parent-exit-writer"), nil
}
