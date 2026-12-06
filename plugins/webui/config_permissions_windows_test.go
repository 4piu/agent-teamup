package webui

import (
	"sync"
	"testing"

	"golang.org/x/sys/windows"
)

func restrictConfigWrites(t *testing.T, directory string) func() {
	t.Helper()
	// Preserve access to the existing lock file and the config documents, but
	// deny creating a new file (including the atomic replacement's temp file).
	unlock, err := lockDirectory(directory)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	original, err := windows.GetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := original.DACL()
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := original.Control()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	directoryAccess := "(D;;0x2;;;" + sid + ")(A;;GA;;;" + sid + ")"
	childAccess := "(A;OICIIO;GA;;;" + sid + ")"
	blocked, err := windows.SecurityDescriptorFromString("D:P" + directoryAccess + childAccess)
	if err != nil {
		t.Fatal(err)
	}
	restricted, _, err := blocked.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, restricted, nil); err != nil {
		t.Fatal(err)
	}
	restore := sync.OnceFunc(func() {
		flags := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
		if control&windows.SE_DACL_PROTECTED != 0 {
			flags = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
		}
		if err := windows.SetNamedSecurityInfo(directory, windows.SE_FILE_OBJECT, flags, nil, nil, dacl, nil); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(restore)
	return restore
}
