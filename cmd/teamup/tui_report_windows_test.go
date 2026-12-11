package main

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func TestMenuReportOverridesInheritedWindowsAccess(t *testing.T) {
	user, err := project.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "shared")
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("O:" + user.String() + "D:P(A;OICI;FA;;;" + user.String() + ")(A;OICI;GR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	attributes := windows.SecurityAttributes{
		Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor,
	}
	if err := windows.CreateDirectory(name, &attributes); err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(dir, "ordinary.txt")
	if err := os.WriteFile(control, []byte("ordinary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := project.CheckPrivatePath(control, false); err == nil {
		t.Fatal("control file did not inherit the broader access")
	}
	report := filepath.Join(dir, "report.txt")
	if err := saveTUIReport(report, "private"); err != nil {
		t.Fatal(err)
	}
	if err := project.CheckPrivatePath(report, false); err != nil {
		t.Fatal(err)
	}
	security, err := windows.GetNamedSecurityInfo(report, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	flags, _, err := security.Control()
	if err != nil || flags&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("control flags %#x: %v", flags, err)
	}
	owner, _, err := security.Owner()
	if err != nil || !owner.Equals(user) {
		t.Fatalf("report owner %v: %v", owner, err)
	}
	dacl, _, err := security.DACL()
	if err != nil || dacl.AceCount != 1 {
		t.Fatalf("report DACL %+v: %v", dacl, err)
	}
}
