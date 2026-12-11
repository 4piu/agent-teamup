package plugininstall

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"golang.org/x/sys/windows"
)

func TestInstallLocalWithEntrypointExecuteAccess(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	for _, access := range []string{"allowed", "denied"} {
		t.Run(access, func(t *testing.T) {
			root := testProject(t)
			source := testBundle(t, "1.0.0")
			program := filepath.Join(source, toolchain.ProgramName("fixture-service"))
			rules := "(A;;FA;;;" + sid + ")"
			if access == "denied" {
				rules = "(D;;0x20;;;" + sid + ")" + rules
			}
			descriptor, err := windows.SecurityDescriptorFromString("D:P" + rules)
			if err != nil {
				t.Fatal(err)
			}
			acl, _, err := descriptor.DACL()
			if err != nil {
				t.Fatal(err)
			}
			if err := windows.SetNamedSecurityInfo(program, windows.SE_FILE_OBJECT,
				windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
				t.Fatal(err)
			}
			installed, err := InstallLocal(t.Context(), root, source)
			if access == "denied" {
				if !errors.Is(err, plugins.ErrInvalidManifest) {
					t.Fatalf("installing inaccessible program returned %v", err)
				}
				document, err := toolchain.Read(root)
				if err != nil || len(document.Plugins) != 0 {
					t.Fatalf("unusable program selected: %#v, %v", document.Plugins, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := plugins.LoadManifest(installed.ManifestPath); err != nil {
				t.Fatal(err)
			}
			digest, err := toolchain.BundleDigest(filepath.Dir(installed.ManifestPath))
			if err != nil || digest != installed.Digest {
				t.Fatalf("published digest = %s, %v, want %s", digest, err, installed.Digest)
			}
		})
	}
}
