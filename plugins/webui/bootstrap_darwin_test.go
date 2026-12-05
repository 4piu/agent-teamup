package webui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDarwinCoreEndpoint(t *testing.T) {
	command := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR")
	command.Env = []string{}
	output, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	directory := strings.TrimSpace(string(output))
	if !filepath.IsAbs(directory) {
		t.Fatalf("getconf returned a non-absolute user temp directory: %q", directory)
	}
	const projectID = "prj_00000000000000000000000000"
	const otherProjectID = "prj_00000000000000000000000004"
	basename := "teamup-v1-" + projectID + ".sock"
	want := filepath.Join(directory, basename)
	// The native gate supplies the result of calling the landed core's
	// localruntime.Endpoint with this project ID and effective UID.
	if core := os.Getenv("TEAMUP_TEST_CORE_ENDPOINT"); core != "" && core != want {
		t.Fatalf("plugin endpoint %q differs from core endpoint %q", want, core)
	}
	foreign := t.TempDir()
	t.Setenv("TMPDIR", foreign)
	if !validCoreEndpoint(projectID, want) {
		t.Fatalf("refused this user's project endpoint %q", want)
	}
	for name, address := range map[string]string{
		"another user directory": filepath.Join(foreign, basename),
		"another project":        filepath.Join(directory, "teamup-v1-"+otherProjectID+".sock"),
		"noncanonical spelling":  filepath.Clean(directory) + "//" + basename,
	} {
		t.Run(name, func(t *testing.T) {
			if validCoreEndpoint(projectID, address) {
				t.Fatalf("accepted %q", address)
			}
		})
	}
}

func TestDarwinCoreEndpointRefusesUnsafeDirectoryAndLongPath(t *testing.T) {
	const projectID = "prj_00000000000000000000000000"
	directory, err := os.MkdirTemp("", "endpoint-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(directory)
	uid := os.Geteuid()
	if got := coreEndpointInUserTemp(projectID, directory, uid+1); got != "" {
		t.Fatalf("accepted a directory owned by another UID: %q", got)
	}
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := coreEndpointInUserTemp(projectID, directory, uid); got != "" {
		t.Fatalf("accepted a directory with mode 0755: %q", got)
	}
	long := filepath.Join(directory, strings.Repeat("a", 103))
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := coreEndpointInUserTemp(projectID, long, uid); got != "" {
		t.Fatalf("accepted an oversized socket address: %q", got)
	}
}
