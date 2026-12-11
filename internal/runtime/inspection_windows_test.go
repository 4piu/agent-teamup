package runtime

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func TestWindowsInspectionReadsExistingConfig(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	selected, err := project.Init(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sid, err := project.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(selected.Root, ".teamup", "config")
	sd, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;;FA;;;" + sid.String() + ")(A;;GR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(config)
	if err != nil {
		t.Fatal(err)
	}
	attrs := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	if err := windows.CreateDirectory(name, &attrs); err != nil {
		t.Fatal(err)
	}
	status, err := GetStatus(t.Context(), selected.Root)
	if err != nil || status.State != "not_running" {
		t.Errorf("GetStatus = %q, %v", status.State, err)
	}
	_, state, err := InspectPassive(t.Context(), selected.Root)
	if err != nil || state != PassiveServerAbsent {
		t.Errorf("InspectPassive = %q, %v", state, err)
	}
}

func TestWindowsInspectionLeavesMissingDirectoriesAbsent(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	selected, err := project.Init(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	status, err := GetStatus(t.Context(), selected.Root)
	if err != nil || status.State != "not_running" {
		t.Fatalf("GetStatus = %q, %v", status.State, err)
	}
	_, state, err := InspectPassive(t.Context(), selected.Root)
	if err != nil || state != PassiveServerAbsent {
		t.Fatalf("InspectPassive = %q, %v", state, err)
	}
	for _, dir := range []string{"config", "data", "programs", "logs", "run"} {
		_, err := os.Lstat(filepath.Join(selected.Root, ".teamup", dir))
		if !os.IsNotExist(err) {
			t.Errorf("expected %s to remain absent, got %v", dir, err)
		}
	}
}
