package webserver

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/project"
	"golang.org/x/sys/windows"
)

func TestConsumeStopClassifiesWindowsACLRefusals(t *testing.T) {
	user, err := project.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	userAllow := "(A;;FA;;;" + user.String() + ")"
	userDenyData := "(D;;0x1;;;" + user.String() + ")"
	publicRead := "(A;;FR;;;WD)"
	for _, test := range []struct {
		name     string
		dacl     string
		denyData bool
		retry    bool
	}{
		{name: "public read", dacl: userAllow + publicRead},
		{name: "public read with data denied to owner", dacl: userDenyData + userAllow + publicRead, denyData: true},
		{name: "private file with data denied to owner", dacl: userDenyData + userAllow, denyData: true, retry: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.denyData {
				disableTestBackupPrivilege(t)
			}
			directory := privateStopTestDirectory(t)
			current := Generation{PID: os.Getpid(), StartedAt: time.Now().UTC()}
			stale := Generation{PID: current.PID, StartedAt: current.StartedAt.Add(-time.Minute)}
			if err := RequestStop(directory, stale); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(directory, stopRequestFile)
			setStopRequestDACL(t, path, test.dacl)
			if test.denyData {
				file, err := project.OpenPrivatePath(path, windows.GENERIC_READ, windows.OPEN_EXISTING, false)
				if file != nil {
					_ = file.Close()
				}
				if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
					t.Fatalf("fixture data-mode open = %v, want access denied", err)
				}
			}
			if err := project.CheckPrivatePath(path, false); (test.retry && err != nil) || (!test.retry && !invalidStatusFile(err)) {
				t.Fatalf("fixture metadata check = %v, want private = %v", err, test.retry)
			}

			stop, err := ConsumeStop(directory, current)
			if stop || (test.retry && !errors.Is(err, windows.ERROR_ACCESS_DENIED)) || (!test.retry && err != nil) {
				t.Errorf("first poll = %v, %v, want retry = %v", stop, err, test.retry)
			}
			if err := RequestStop(directory, current); err != nil {
				t.Fatal(err)
			}
			if test.retry {
				if stop, err := ConsumeStop(directory, current); stop || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
					t.Fatalf("retry with a newer request waiting = %v, %v", stop, err)
				}
				setStopRequestDACL(t, path+".claimed", userAllow)
				if stop, err := ConsumeStop(directory, current); stop || err != nil {
					t.Fatalf("recovered stale claim = %v, %v", stop, err)
				}
			}
			if stop, err := ConsumeStop(directory, current); !stop || err != nil {
				t.Fatalf("current request = %v, %v", stop, err)
			}
		})
	}
}

func setStopRequestDACL(t *testing.T, path, entries string) {
	t.Helper()
	descriptor, err := windows.SecurityDescriptorFromString("D:P" + entries)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

func privateStopTestDirectory(t *testing.T) string {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "requests")
	if err := project.MakePrivateDirectory(directory); err != nil {
		t.Fatal(err)
	}
	return directory
}

// A service account with backup privilege can bypass the fixture's deny ACE.
// Change only the copied token on this test's thread.
func disableTestBackupPrivilege(t *testing.T) {
	t.Helper()
	runtime.LockOSThread()
	if err := windows.ImpersonateSelf(windows.SecurityImpersonation); err != nil {
		runtime.UnlockOSThread()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.RevertToSelf(); err != nil {
			t.Fatal(err)
		}
		runtime.UnlockOSThread()
	})

	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_ADJUST_PRIVILEGES, true, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	name := windows.StringToUTF16Ptr("SeBackupPrivilege")
	var privilege windows.Tokenprivileges
	privilege.PrivilegeCount = 1
	if err := windows.LookupPrivilegeValue(nil, name, &privilege.Privileges[0].Luid); err != nil {
		t.Fatal(err)
	}
	if err := windows.AdjustTokenPrivileges(token, false, &privilege, 0, nil, nil); err != nil {
		t.Fatal(err)
	}
}
