package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebUIAssetsRejectWrongToolchain(t *testing.T) {
	script, err := os.ReadFile("build-webui-assets.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, versions := range []struct {
		name string
		node string
		npm  string
	}{
		{"Node", "v26.13.1", "10.9.8"},
		{"npm", "v22.23.2", "12.2.2"},
	} {
		t.Run(versions.name, func(t *testing.T) {
			repo := t.TempDir()
			for _, dir := range []string{"scripts", "bin", "plugins/webui/assets"} {
				if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			existingAsset := filepath.Join(repo, "plugins/webui/assets/app.js")
			for name, body := range map[string]string{
				"scripts/build-webui-assets.sh": string(script),
				"plugins/webui/assets/app.js":   "previous asset",
				"bin/node":                      "#!/bin/sh\ntest \"$1\" = --version || exit 99\nprintf '%s\\n' " + versions.node + "\n",
				"bin/npm":                       "#!/bin/sh\ntest \"$1\" = --version || exit 99\nprintf '%s\\n' " + versions.npm + "\n",
				"bin/docker": `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = node:22.23.2 ]; then
    shift
    exec "$@"
  fi
  shift
done
exit 98
`,
			} {
				if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			command := exec.Command(filepath.Join(repo, "scripts/build-webui-assets.sh"))
			command.Env = append(os.Environ(), "PATH="+filepath.Join(repo, "bin")+":"+os.Getenv("PATH"))
			out, err := command.CombinedOutput()
			want := "requires Node v22.23.2/npm 10.9.8; found Node " + versions.node + "/npm " + versions.npm
			if err == nil || !strings.Contains(string(out), want) {
				t.Fatalf("wrong-toolchain result: err=%v, output=%q, want %q", err, out, want)
			}
			asset, err := os.ReadFile(existingAsset)
			if err != nil || string(asset) != "previous asset" {
				t.Fatalf("existing asset changed on refusal: %q, %v", asset, err)
			}
		})
	}
}
