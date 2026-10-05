package conformance

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestR8PluginThirdPartyNoticesAreCurrent(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test source")
	}
	repository := filepath.Clean(filepath.Join(filepath.Dir(source), ".."))
	generator := filepath.Join(repository, "scripts", "generate-plugin-notices.sh")

	tests := []struct {
		plugin    string
		required  []string
		forbidden []string
	}{
		{
			plugin: "webui",
			required: []string{
				"Component: npm:json-schema-library",
				"Component: npm:react",
				"Component: npm:react-dom",
			},
			forbidden: []string{
				"Component: npm:@playwright/test",
				"Component: npm:typescript",
				"Component: npm:vite",
			},
		},
		{
			plugin:   "session-manager",
			required: []string{"Component: modernc.org/sqlite"},
		},
		{
			plugin: "discord-bridge",
			required: []string{
				"Component: github.com/disgoorg/disgo",
				"Component: github.com/gorilla/websocket",
				"Local replacement: third_party/gorilla-websocket",
				"Patch record: PATCHES.md",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.plugin, func(t *testing.T) {
			if test.plugin == "webui" {
				if _, err := exec.LookPath("node"); err != nil {
					t.Skip("node is not installed")
				}
				installedLock := filepath.Join(repository, "plugins", "webui", "node_modules", ".package-lock.json")
				if _, err := os.Stat(installedLock); err != nil {
					t.Skip("Web UI dependencies are not installed")
				}
			}

			generated := filepath.Join(t.TempDir(), "THIRD_PARTY_NOTICES.txt")
			command := exec.Command(generator, test.plugin, generated)
			command.Dir = repository
			command.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off")
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generate %s notice inventory: %v\n%s", test.plugin, err, output)
			}
			got, err := os.ReadFile(generated)
			if err != nil {
				t.Fatal(err)
			}
			trackedPath := filepath.Join(repository, "plugins", test.plugin, "THIRD_PARTY_NOTICES.txt")
			want, err := os.ReadFile(trackedPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%s third-party notices are stale; run scripts/generate-plugin-notices.sh %s plugins/%s/THIRD_PARTY_NOTICES.txt", test.plugin, test.plugin, test.plugin)
			}
			text := string(want)
			if !strings.Contains(text, "Component: Go standard library and runtime") {
				t.Error("notice inventory omits the Go runtime")
			}
			for _, required := range test.required {
				if !strings.Contains(text, required) {
					t.Errorf("notice inventory omitted %q", required)
				}
			}
			for _, forbidden := range test.forbidden {
				if strings.Contains(text, forbidden) {
					t.Errorf("notice inventory unexpectedly includes development dependency %q", forbidden)
				}
			}
		})
	}
}
