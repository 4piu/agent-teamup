package toolchain

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestReplacePinWaitsForTransientWindowsHandle(t *testing.T) {
	dir := t.TempDir()
	oldPin := filepath.Join(dir, "toolchain.json")
	newPin := filepath.Join(dir, ".toolchain.tmp")
	for path, content := range map[string]string{oldPin: "old", newPin: "new"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	name, err := windows.UTF16PtrFromString(oldPin)
	if err != nil {
		t.Fatal(err)
	}
	// Another Windows reader can hold a pin open without sharing delete.
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	time.AfterFunc(500*time.Millisecond, func() { closed <- windows.CloseHandle(handle) })
	replaceErr := replacePin(newPin, oldPin)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if replaceErr != nil {
		t.Fatal(replaceErr)
	}
	data, err := os.ReadFile(oldPin)
	if err != nil || string(data) != "new" {
		t.Fatalf("published pin = %q, %v", data, err)
	}
}
