package webserver

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func TestConsumeStopDiscardsClaimReadableByEveryone(t *testing.T) {
	directory := t.TempDir()
	current := Generation{PID: os.Getpid(), StartedAt: time.Now().UTC()}
	if err := RequestStop(directory, current); err != nil {
		t.Fatal(err)
	}
	user, err := project.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.String() + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, stopRequestFile)
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if stop, err := ConsumeStop(directory, current); stop || err != nil {
		t.Fatalf("nonprivate claim = %v, %v", stop, err)
	}
	if err := RequestStop(directory, current); err != nil {
		t.Fatal(err)
	}
	if stop, err := ConsumeStop(directory, current); !stop || err != nil {
		t.Fatalf("nonprivate claim blocked the current request: %v, %v", stop, err)
	}
}
