package codex

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func createUnixRuntimeDirectory() (string, string, error) {
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil || !filepath.IsAbs(temp) {
		return "", "", errors.New("canonicalize Codex App Server directory")
	}
	// Keep the leaf short on Windows to leave room for the user's temp path.
	directory := filepath.Join(temp, "t-"+rand.Text()[:12])
	socket := filepath.Join(directory, "app.sock")
	if len(socket) > maximumUnixSocketPath {
		return "", "", errors.New("Codex App Server socket path is too long")
	}
	sid, err := project.CurrentUserSID()
	if err != nil {
		return "", "", err
	}
	descriptor, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;OICI;FA;;;" + sid.String() + ")")
	if err != nil {
		return "", "", err
	}
	name, err := windows.UTF16PtrFromString(directory)
	if err != nil {
		return "", "", err
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	if err := windows.CreateDirectory(name, &attributes); err != nil {
		return "", "", errors.New("create private Codex App Server directory")
	}
	return directory, socket, nil
}

func validatePrivateSocketDirectory(path string) error {
	user, err := project.CurrentUserSID()
	if err != nil {
		return err
	}
	file, err := project.OpenPrivatePath(path, 0, windows.OPEN_EXISTING, true)
	if err != nil {
		return err
	}
	defer file.Close()
	descriptor, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	return validateSocketDirectoryAccess(descriptor, user)
}

func validateSocketDirectoryAccess(descriptor *windows.SECURITY_DESCRIPTOR, user *windows.SID) error {
	refused := errors.New("socket directory must be private and owned by the current user")
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil || !owner.Equals(user) {
		return refused
	}
	control, _, err := descriptor.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return refused
	}
	acl, _, err := descriptor.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		return refused
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(acl, 0, &ace); err != nil {
		return err
	}
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE ||
		!(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(user) {
		return refused
	}
	return nil
}

func validatePrivateUnixSocket(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) > maximumUnixSocketPath {
		return errors.New("App Server socket path must be short, canonical, and absolute")
	}
	if err := validatePrivateSocketDirectory(filepath.Dir(path)); err != nil {
		return errors.New("App Server socket directory must be private and owned by the current user")
	}
	info, err := os.Lstat(path)
	refused := errors.New("App Server endpoint must be a private Unix socket owned by the current user")
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode()&os.ModeSymlink != 0 {
		return refused
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return refused
	}
	user, err := project.CurrentUserSID()
	if err != nil || !socketAccessIsPrivate(descriptor, user) {
		return refused
	}
	return nil
}

func protectSocketWhenReady(path string) error {
	if _, err := os.Lstat(path); err != nil {
		return err
	}
	return validatePrivateUnixSocket(path)
}

func socketAccessIsPrivate(descriptor *windows.SECURITY_DESCRIPTOR, user *windows.SID) bool {
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil || (!owner.Equals(user) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
		return false
	}
	acl, _, err := descriptor.DACL()
	if err != nil || acl == nil {
		return false
	}
	for index := uint32(0); index < uint32(acl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, index, &ace); err != nil {
			return false
		}
		if ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(user) && !sid.IsWellKnown(windows.WinLocalSystemSid) && !sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
			return false
		}
	}
	return true
}
