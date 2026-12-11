package plugininstall

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestInstallLocalWithEntrypointExecuteAccess(t *testing.T) {
	const fixtureEnv = "TEAMUP_TEST_EXECUTABLE_SOURCE"
	if source := os.Getenv(fixtureEnv); source != "" {
		root := os.Getenv("TEAMUP_TEST_EXECUTABLE_PROJECT")
		mode, err := strconv.ParseUint(os.Getenv("TEAMUP_TEST_EXECUTABLE_MODE"), 8, 32)
		if err != nil {
			t.Fatal(err)
		}
		program := filepath.Join(source, toolchain.ProgramName("fixture-service"))
		info, err := os.Stat(program)
		if err != nil {
			t.Fatal(err)
		}
		owned := info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
		if info.Mode().Perm() != os.FileMode(mode) || owned != (mode == 0o700) {
			t.Fatalf("program mode = %04o, owned by installer = %v", info.Mode().Perm(), owned)
		}
		if mode == 0o640 {
			if _, err := exec.Command(program).CombinedOutput(); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("executing inaccessible program returned %v", err)
			}
			if _, err := InstallLocal(t.Context(), root, source); !errors.Is(err, plugins.ErrInvalidManifest) {
				t.Fatalf("installing inaccessible program returned %v", err)
			}
			document, err := toolchain.Read(root)
			if err != nil || len(document.Plugins) != 0 {
				t.Fatalf("unusable program selected: %#v, %v", document.Plugins, err)
			}
			return
		}
		if output, err := exec.Command(program).CombinedOutput(); err != nil {
			t.Fatalf("execute access: %v\n%s", err, output)
		}
		installed, err := InstallLocal(t.Context(), root, source)
		if err != nil {
			t.Fatal(err)
		}
		published := filepath.Dir(installed.ManifestPath)
		manifest, err := plugins.LoadManifest(installed.ManifestPath)
		if err != nil {
			t.Fatal(err)
		}
		info, err = os.Stat(manifest.Entrypoint.Executable)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o500 {
			t.Fatalf("published program mode = %04o, want 0500", info.Mode().Perm())
		}
		if digest, err := toolchain.BundleDigest(published); err != nil || digest != installed.Digest {
			t.Fatalf("published digest = %s, %v, want %s", digest, err, installed.Digest)
		}
		if replay, err := InstallLocal(t.Context(), root, source); err != nil || replay.Changed || replay.Digest != installed.Digest {
			t.Fatalf("repeat install = %+v, %v", replay, err)
		}
		return
	}

	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("unshare is needed for an isolated user namespace")
	}
	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Skip("setpriv is needed to remove the installer child's capabilities")
	}
	namespace := []string{"-Ur", "--map-subids"}
	if output, err := exec.Command(unshare, append(namespace, "true")...).CombinedOutput(); err != nil {
		t.Skipf("user namespace with subordinate IDs unavailable: %v: %s", err, output)
	}

	const run = `
if [ "$4" != 0700 ]; then
	{
		read -r _ _ _
		read -r owner _ _
	} </proc/self/uid_map
	group=0
	if [ "$4" = 0605 ]; then
		{
			read -r _ _ _
			read -r group _ _
		} </proc/self/gid_map
	fi
	chown "$owner:$group" "$1"
fi
chmod "$4" "$1"
exec "$2" --bounding-set=-all --inh-caps=-all --ambient-caps=-all --securebits=+noroot "$3" -test.run '^TestInstallLocalWithEntrypointExecuteAccess$'
`
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, access := range []struct {
		name string
		mode string
	}{
		{"owner", "0700"},
		{"group", "0650"},
		{"other", "0605"},
		{"none", "0640"},
	} {
		t.Run(access.name, func(t *testing.T) {
			root := testProject(t)
			source := testBundle(t, "1.0.0")
			program := filepath.Join(source, toolchain.ProgramName("fixture-service"))
			command := exec.Command(unshare, append(namespace, "sh", "-ec", run, "sh", program, setpriv, binary, access.mode)...)
			command.Env = append(os.Environ(), fixtureEnv+"="+source, "TEAMUP_TEST_EXECUTABLE_PROJECT="+root,
				"TEAMUP_TEST_EXECUTABLE_MODE="+access.mode)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("installation with program mode %s: %v\n%s", access.mode, err, output)
			}
		})
	}
}
