package project

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestCheckStableDirectoryWindowsAncestors(t *testing.T) {
	profile, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{`C:\`, profile} {
		t.Run(path, func(t *testing.T) {
			if err := CheckStableDirectory(path); err != nil {
				t.Errorf("CheckStableDirectory(%q): %v", path, err)
			}
		})
	}
}

func TestCheckStableDirectoryWindowsAllowACE(t *testing.T) {
	user, err := CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	const modifyRights = 0x1301bf
	for _, test := range []struct {
		name    string
		trustee string
		flags   string
		rights  uint32
		allow   bool
	}{
		{name: "applies to folder", trustee: "AU", flags: "OICI", rights: modifyRights},
		{name: "inherit only", trustee: "AU", flags: "OICIIO", rights: modifyRights, allow: true},
		{name: "TrustedInstaller", trustee: "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464", flags: "OICI", rights: modifyRights, allow: true},
		{name: "delete child only", trustee: "AU", rights: 0x0040}, // FILE_DELETE_CHILD
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ancestor")
			name, err := windows.UTF16PtrFromString(path)
			if err != nil {
				t.Fatal(err)
			}
			sddl := fmt.Sprintf("O:%sD:P(A;;FA;;;%s)(A;%s;0x%x;;;%s)", user, user, test.flags, test.rights, test.trustee)
			descriptor, err := windows.SecurityDescriptorFromString(sddl)
			if err != nil {
				t.Fatal(err)
			}
			attributes := windows.SecurityAttributes{
				Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
				SecurityDescriptor: descriptor,
			}
			if err := windows.CreateDirectory(name, &attributes); err != nil {
				t.Fatal(err)
			}

			if err := CheckPrivatePath(path, true); err == nil {
				t.Errorf("CheckPrivatePath(%q, true) accepted an ACE for %s", path, test.trustee)
			}
			err = CheckStableDirectory(path)
			if test.allow {
				if err != nil {
					t.Errorf("CheckStableDirectory(%q): %v", path, err)
				}
				return
			}
			want := "plugin ancestor " + path + " can be changed by another account"
			if err == nil || err.Error() != want {
				t.Errorf("CheckStableDirectory(%q) = %v, want %q", path, err, want)
			}
		})
	}
}

func TestWindowsPathOwnerSID(t *testing.T) {
	user, err := CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		sid      string
		ancestor bool
		private  bool
	}{
		{name: "current user", sid: user.String(), ancestor: true, private: true},
		{name: "Administrators", sid: "S-1-5-32-544", ancestor: true, private: true},
		{name: "SYSTEM", sid: "S-1-5-18", ancestor: true},
		{name: "TrustedInstaller", sid: "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464", ancestor: true},
		{name: "another account", sid: "S-1-5-21-1-2-3-1001"},
	} {
		t.Run(test.name, func(t *testing.T) {
			owner, err := windows.StringToSid(test.sid)
			if err != nil {
				t.Fatal(err)
			}
			if got := trustedPathOwnerSID(owner, user, true); got != test.ancestor {
				t.Errorf("trusted ancestor owner = %v, want %v", got, test.ancestor)
			}
			if got := trustedPathOwnerSID(owner, user, false); got != test.private {
				t.Errorf("trusted private owner = %v, want %v", got, test.private)
			}
		})
	}
}

func TestNewStateUsesPrivateAccessUnderSharedDirectory(t *testing.T) {
	user, err := CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(t.TempDir(), "state")
	name, err := windows.UTF16PtrFromString(parent)
	if err != nil {
		t.Fatal(err)
	}
	sddl := fmt.Sprintf("O:%sD:P(A;OICI;FA;;;%s)(A;OICI;GR;;;WD)", user, user)
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	attributes := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: descriptor,
	}
	if err := windows.CreateDirectory(name, &attributes); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(parent, "new", "nested")
	if err := MakePrivateDirectoryTree(child); err != nil {
		t.Fatal(err)
	}
	temporary, err := CreatePrivateTempDirectory(parent, "stage-")
	if err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{filepath.Dir(child), child, temporary} {
		if err := CheckPrivatePath(directory, true); err != nil {
			t.Fatal(err)
		}
	}
	file, err := CreatePrivateFile(filepath.Join(parent, "new.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivatePath(file.Name(), false); err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivatePath(parent, true); err == nil {
		t.Fatal("using the existing shared directory changed its access list")
	}
}
