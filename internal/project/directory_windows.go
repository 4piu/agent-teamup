package project

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func ensurePrivateDirectory(path string) error {
	return MakePrivateDirectoryIfAbsent(path)
}

// MakePrivateDirectory creates a protected user-owned directory or validates
// an existing directory without changing its ownership or access list.
func MakePrivateDirectory(path string) error {
	if err := CreatePrivateDirectory(path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return CheckPrivatePath(path, true)
}

// CreatePrivateDirectory creates a directory with a protected user-only ACL.
func CreatePrivateDirectory(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes, err := privateSecurityAttributes("OICI")
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(name, attributes); err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// CreatePrivateTemp creates a private file using the os.CreateTemp pattern syntax.
func CreatePrivateTemp(dir, pattern string) (*os.File, error) {
	attributes, err := privateSecurityAttributes("")
	if err != nil {
		return nil, err
	}
	prefix, suffix := pattern, ""
	if index := strings.LastIndexByte(pattern, '*'); index >= 0 {
		prefix, suffix = pattern[:index], pattern[index+1:]
	}
	for {
		path := filepath.Join(dir, prefix+rand.Text()+suffix)
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return nil, err
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, attributes, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, &os.PathError{Op: "create", Path: path, Err: err}
		}
		return os.NewFile(uintptr(handle), path), nil
	}
}

func privateSecurityAttributes(inheritance string) (*windows.SecurityAttributes, error) {
	user, err := CurrentUserSID()
	if err != nil {
		return nil, err
	}
	descriptor, err := windows.SecurityDescriptorFromString("O:" + user.String() + "D:P(A;" + inheritance + ";FA;;;" + user.String() + ")")
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}, nil
}

func CurrentUserSID() (*windows.SID, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return user.User.Sid, nil
}

// OpenPrivatePath checks the object through the same handle the caller uses.
func OpenPrivatePath(path string, access, disposition uint32, directory bool) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, access|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err := CheckPrivateHandle(path, handle, directory); err != nil {
		windows.CloseHandle(handle)
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func CheckPrivateHandle(path string, handle windows.Handle, directory bool) error {
	return checkPathAccess(path, handle, directory, false)
}

// CheckStableDirectory allows shared read access to an ancestor of a private
// file, but refuses permissions that can replace the ancestor or its children.
func CheckStableDirectory(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer windows.CloseHandle(handle)
	return checkPathAccess(path, handle, true, true)
}

const trustedInstallerSID = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"

func trustedPathOwnerSID(owner, user *windows.SID, sharedAncestor bool) bool {
	if sharedAncestor {
		return trustedPathAccessSID(owner, user, true)
	}
	return owner.Equals(user) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid)
}

func trustedPathAccessSID(sid, user *windows.SID, sharedAncestor bool) bool {
	return sid.Equals(user) || sid.IsWellKnown(windows.WinLocalSystemSid) ||
		sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) ||
		(sharedAncestor && sid.String() == trustedInstallerSID)
}

// PathAccessRefusal reports an object that failed file-type or privacy checks.
type PathAccessRefusal struct {
	message string
}

func (err *PathAccessRefusal) Error() string { return err.message }

func checkPathAccess(path string, handle windows.Handle, directory, sharedAncestor bool) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	refusal := fmt.Sprintf("local runtime: %s must be private to you (owner you or Administrators; access only you, SYSTEM and Administrators)", path)
	if sharedAncestor {
		refusal = fmt.Sprintf("plugin ancestor %s can be changed by another account", path)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != directory {
		return &PathAccessRefusal{message: refusal}
	}
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return &os.PathError{Op: "read security descriptor", Path: path, Err: err}
	}
	user, err := CurrentUserSID()
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil || !trustedPathOwnerSID(owner, user, sharedAncestor) {
		return &PathAccessRefusal{message: refusal}
	}
	acl, _, err := descriptor.DACL()
	if err != nil || acl == nil {
		return &PathAccessRefusal{message: refusal}
	}
	for index := uint32(0); index < uint32(acl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, index, &ace); err != nil {
			return err
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			if sharedAncestor {
				const fileDeleteChild = 0x0040
				const replaceRights = windows.DELETE | fileDeleteChild | windows.FILE_WRITE_ATTRIBUTES |
					windows.FILE_WRITE_EA | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL
				if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Mask&replaceRights == 0 {
					continue
				}
			}
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !trustedPathAccessSID(sid, user, sharedAncestor) {
				return &PathAccessRefusal{message: refusal}
			}
		default:
			return &PathAccessRefusal{message: refusal}
		}
	}
	return nil
}

// OpenStateFile opens an existing file normally and supplies a private ACL
// when the call creates a file. Existing access lists are left in place.
func OpenStateFile(path string, access, disposition uint32) (*os.File, error) {
	return openStatePath(path, access, disposition, windows.FILE_ATTRIBUTE_NORMAL)
}

func openStatePath(path string, access, disposition, flags uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	var attributes *windows.SecurityAttributes
	if disposition == windows.CREATE_NEW || disposition == windows.OPEN_ALWAYS {
		attributes, err = privateSecurityAttributes("")
		if err != nil {
			return nil, err
		}
	}
	handle, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, attributes, disposition, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

func openBinding(path string) (*os.File, error) {
	return openStatePath(path, windows.GENERIC_READ|windows.READ_CONTROL, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT)
}

func validateBindingMetadata(path string, file *os.File, _ fs.FileInfo) error {
	if file == nil {
		return nil
	}
	descriptor, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	user, err := CurrentUserSID()
	if err != nil {
		return err
	}
	if !trustedPathOwnerSID(owner, user, false) {
		return fmt.Errorf("%s belongs to another account; run Teamup in a project configured for your account", path)
	}
	return nil
}

func syncDirectory(string) error { return nil }

func CheckPrivatePath(path string, directory bool) error {
	file, err := OpenPrivatePath(path, 0, windows.OPEN_EXISTING, directory)
	if err != nil {
		return err
	}
	return file.Close()
}

// CreatePrivateFile exclusively creates a new private file for writing.
func CreatePrivateFile(path string) (*os.File, error) {
	return OpenStateFile(path, windows.GENERIC_WRITE, windows.CREATE_NEW)
}
