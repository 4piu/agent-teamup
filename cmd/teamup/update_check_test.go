package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUpdateCheckAnswersFromTheReleaseSource(t *testing.T) {
	for _, tt := range []struct {
		name, installed, want string
		packages              []string
		fail, outside         bool
	}{
		{"newer", "1.0.0", "teamup: 1.0.0 → 2.0.0 available\n", []string{"teamup", "core"}, false, false},
		{"current", "2.0.0", "teamup: up to date (2.0.0)\n", []string{"teamup"}, false, false},
		{"no release", "1.0.0", "teamup: no stable release for this computer\n", []string{"core"}, false, false},
		{"source", "dev", "teamup: built from source (dev); no release check\n", nil, false, false},
		{"read failure", "1.0.0", "", nil, true, false},
		{"outside project", "1.0.0", "teamup: 1.0.0 → 2.0.0 available\n", []string{"teamup"}, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			localAppData := setInstallFixtureHome(t, home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
			t.Setenv("APPDATA", filepath.Join(home, "config"))
			launcher := installedLauncherFixturePath(home, localAppData)
			copyTestCommand(t, launcher,
				commandFixture{Default: `{"manager":{"version":"` + tt.installed + `"}}`})
			settings, err := channelSettingsPath()
			if err != nil {
				t.Fatal(err)
			}
			readFile := func(path string) []byte {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			launcherBefore := readFile(launcher)
			var root, pins string
			var pinnedBefore []byte
			if tt.outside {
				root = t.TempDir()
			} else {
				selected := webTestProject(t)
				pinUpdateParts(t, selected)
				root = selected.Root
				pins = filepath.Join(root, ".teamup", "toolchain.json")
				pinnedBefore = readFile(pins)
				writeUpdateCache(root, updateCheckFile{CheckedAt: time.Now(), Channel: "stable", Newest: map[string]string{"teamup": "9.0.0"}})
			}
			t.Chdir(root)
			readCache := func() []byte {
				raw, err := os.ReadFile(updateCheckPath(root))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return raw
			}
			old := readCache()
			var requests atomic.Int32
			var fail atomic.Bool
			fail.Store(tt.fail)
			t.Setenv("TEAMUP_RELEASE_API_BASE", releaseSource(t, &requests, &fail, "2.0.0", tt.packages...))
			stdout, stderr := captureUpdateOutput(t)
			code := runCommand([]string{"update", "--check"})
			out, diagnostic := readUpdateOutput(t, stdout), readUpdateOutput(t, stderr)
			if out != tt.want {
				t.Fatalf("stdout = %q, want %q (exit=%d, stderr=%q)", out, tt.want, code, diagnostic)
			}
			if tt.fail {
				if code != 1 || !strings.HasPrefix(diagnostic, "teamup: couldn't check the stable releases: ") || strings.Count(diagnostic, "\n") != 1 || !bytes.Equal(old, readCache()) {
					t.Fatalf("failed read: exit=%d, stderr=%q, cache=%s", code, diagnostic, readCache())
				}
			} else if code != 0 || diagnostic != "" {
				t.Fatalf("exit=%d, stderr=%q", code, diagnostic)
			}
			if !bytes.Equal(launcherBefore, readFile(launcher)) || pins != "" && !bytes.Equal(pinnedBefore, readFile(pins)) {
				t.Fatal("the check changed an installation")
			}
			if _, err := os.Stat(settings); !os.IsNotExist(err) {
				t.Fatalf("the check changed channel settings: %v", err)
			}
			if tt.outside && len(readCache()) != 0 {
				t.Fatal("created a project cache outside a project")
			}
			if !tt.outside && !tt.fail && tt.installed != "dev" {
				newest, ok := readUpdateCache(root, "stable", time.Now())
				expected := "2.0.0"
				if tt.name == "no release" {
					expected = ""
				}
				if !ok || newest["teamup"] != expected || len(newest) > 1 {
					t.Fatalf("cache = %v, valid=%t, want teamup=%q", newest, ok, expected)
				}
			}
			wantRequests := int32(1)
			if tt.installed == "dev" {
				wantRequests = 0
				if !bytes.Equal(old, readCache()) {
					t.Fatal("check from source rewrote the cache")
				}
			}
			if requests.Load() != wantRequests {
				t.Fatalf("release requests = %d, want %d", requests.Load(), wantRequests)
			}
		})
	}
}

func TestUpdateCheckRejectsChannelInEitherOrder(t *testing.T) {
	const want = "teamup: --check takes no --channel; choose the channel with teamup channel\n"
	for _, args := range [][]string{
		{"update", "--check", "--channel", "dev"},
		{"update", "--channel", "dev", "--check"},
	} {
		var stderr bytes.Buffer
		if code := reportCommandResult(args, run(args), &stderr); code != 2 || stderr.String() != want {
			t.Errorf("%v: exit=%d stderr=%q, want exit 2 and %q", args, code, stderr.String(), want)
		}
	}
}
