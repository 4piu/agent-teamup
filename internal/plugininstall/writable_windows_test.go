//go:build windows

package plugininstall

import (
	"testing"

	"golang.org/x/sys/windows"
)

// clearReadOnlyMark removes the read-only attribute the install gives
// published files, so a test can edit one the way a person could.
func clearReadOnlyMark(t testing.TB, path string) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	attributes, err := windows.GetFileAttributes(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetFileAttributes(name, attributes&^windows.FILE_ATTRIBUTE_READONLY); err != nil {
		t.Fatal(err)
	}
}
