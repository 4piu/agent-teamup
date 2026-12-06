package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func TestWindowsInspectionRefusesUnsafeConfig(t *testing.T) {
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
	expectRefusal := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), config+" must be private to you") {
			t.Errorf("want private-folder refusal for %s, got %v", config, err)
		}
	}
	t.Run("status", func(t *testing.T) {
		status, err := GetStatus(t.Context(), selected.Root)
		t.Logf("state=%q err=%v", status.State, err)
		expectRefusal(t, err)
	})
	t.Run("passive", func(t *testing.T) {
		_, state, err := InspectPassive(t.Context(), selected.Root)
		t.Logf("state=%q err=%v", state, err)
		expectRefusal(t, err)
	})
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
