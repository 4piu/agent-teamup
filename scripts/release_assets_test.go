//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReleaseAssetsStagesEveryPlatform(t *testing.T) {
	for _, tc := range []struct {
		name, failingPlatform string
	}{
		{name: "complete release"},
		{name: "failed Mac build", failingPlatform: "darwin_arm64"},
		{name: "failed Windows build", failingPlatform: "windows_amd64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			scripts := filepath.Join(repo, "scripts")
			if err := os.Mkdir(scripts, 0o755); err != nil {
				t.Fatal(err)
			}
			copyScript := func(name string) {
				t.Helper()
				data, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(scripts, name), data, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			copyScript("release-assets.sh")
			copyScript("platforms.txt")
			writeStub := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(scripts, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			writeStub("build-release.sh", `#!/bin/sh
set -eu
mkdir -p "$4"
printf 'manager\n' >"$4/teamup_${1}_${5}.tar.gz"
printf 'core\n' >"$4/teamup-core_${1}_${5}.tar.gz"
printf 'per-platform checksums\n' >"$4/SHA256SUMS"
`)
			writeStub("build-plugin-release.sh", `#!/bin/sh
set -eu
if [ "$6" = "${FAIL_PLATFORM:-}" ] && [ "$1" = session-manager ]; then
  printf '%s plugin build failed\n' "$6" >&2
  exit 1
fi
artifact=teamup-${1}_${2}_${6}.tar.gz
printf '%s\n' "$1" >"$5/$artifact"
(cd "$5" && sha256sum "$artifact" >"$artifact.sha256")
`)
			writeStub("install.sh", "#!/bin/sh\n")
			writeStub("install.ps1", "# PowerShell installer\n")

			const version = "1.2.3"
			output := filepath.Join(repo, "output")
			command := exec.Command(filepath.Join(scripts, "release-assets.sh"), version, strings.Repeat("0", 40), "0", output)
			command.Env = append(os.Environ(),
				"TEAMUP_RELEASE_PLATFORMS_FILE="+filepath.Join(scripts, "platforms.txt"),
				"FAIL_PLATFORM="+tc.failingPlatform)
			log, err := command.CombinedOutput()
			if tc.failingPlatform != "" {
				if err == nil || !strings.Contains(string(log), tc.failingPlatform+" plugin build failed") {
					t.Fatalf("failed %s build: err=%v, output=%s", tc.failingPlatform, err, log)
				}
			} else if err != nil {
				t.Fatalf("assemble release: %v\n%s", err, log)
			}

			entries, err := os.ReadDir(output)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			if tc.failingPlatform != "" {
				if len(names) != 0 {
					t.Fatalf("failed release left assets in output: %v", names)
				}
				return
			}

			checksummed := []string{"install.ps1", "install.sh"}
			for _, platform := range []string{"darwin_arm64", "linux_amd64", "windows_amd64"} {
				for _, program := range []string{"teamup", "teamup-core", "teamup-session-manager", "teamup-webui"} {
					archive := program + "_" + version + "_" + platform + ".tar.gz"
					checksummed = append(checksummed, archive)
					if program == "teamup-webui" || program == "teamup-session-manager" {
						checksummed = append(checksummed, archive+".sha256")
					}
				}
			}
			slices.Sort(checksummed)
			wantNames := append([]string{"SHA256SUMS"}, checksummed...)
			if !slices.Equal(names, wantNames) {
				t.Fatalf("release assets = %v, want %v", names, wantNames)
			}
			check := exec.Command("sha256sum", "--strict", "-c", "SHA256SUMS")
			check.Dir = output
			verified, err := check.CombinedOutput()
			if err != nil {
				t.Fatalf("verify release assets: %v\n%s", err, verified)
			}
			var verifiedNames []string
			for line := range strings.Lines(string(verified)) {
				verifiedNames = append(verifiedNames, strings.TrimSuffix(strings.TrimSpace(line), ": OK"))
			}
			slices.Sort(verifiedNames)
			if !slices.Equal(verifiedNames, checksummed) {
				t.Fatalf("verified files = %v, want %v", verifiedNames, checksummed)
			}
		})
	}
}
