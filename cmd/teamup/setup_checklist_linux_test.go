//go:build linux

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"golang.org/x/sys/unix"
)

func TestSetupChecklistCancelRestoresTerminalWithoutWritingProject(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "teamup")
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	for _, tc := range []struct {
		name string
		key  byte
	}{
		{"interrupt", 3},
		{"terminal end of input", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			master, slave, err := openLinuxPTY()
			if err != nil {
				t.Fatal(err)
			}
			defer master.Close()
			defer slave.Close()
			fd := int(slave.Fd())
			if err := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Col: 80, Row: 24}); err != nil {
				t.Fatal(err)
			}
			before, err := unix.IoctlGetTermios(fd, unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "setup", "--connect", "none")
			cmd.Dir = root
			cmd.Env = terminalMenuPTYEnv(root)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
			var output synchronizedOutput
			go func() { _, _ = io.Copy(&output, master) }()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}()
			for !output.contains("Enter confirm") {
				select {
				case <-ctx.Done():
					t.Fatalf("checklist did not appear: %q", output.string())
				case <-time.After(5 * time.Millisecond):
				}
			}
			if _, err := master.Write([]byte{tc.key}); err != nil {
				t.Fatal(err)
			}
			var exit *exec.ExitError
			if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("exit = %v, output = %q", err, output.string())
			}
			for !output.contains("Nothing changed.\r\n") {
				select {
				case <-ctx.Done():
					t.Fatalf("cancellation line missing: %q", output.string())
				case <-time.After(5 * time.Millisecond):
				}
			}
			if strings.Contains(output.string(), "Set up this folder") {
				t.Fatalf("setup started after cancellation: %q", output.string())
			}
			after, err := unix.IoctlGetTermios(fd, unix.TCGETS)
			if err != nil || *before != *after {
				t.Fatalf("terminal was not restored: before %+v, after %+v, error %v", before, after, err)
			}
			if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
				t.Fatalf("cancelled setup wrote project files: %v, %v", files, err)
			}
		})
	}
}

func TestSetupWebUIInstallWithSharedDirectories(t *testing.T) {
	for _, name := range []string{"shared project", "shared state directory", "shared source", "shared installed bundle"} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			root := filepath.Join(parent, "room")
			state := filepath.Join(root, ".teamup")
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if name == "shared project" {
				for _, dir := range []string{parent, root} {
					if err := os.Chmod(dir, 0o775); err != nil {
						t.Fatal(err)
					}
				}
			}
			if name == "shared state directory" {
				if err := os.Mkdir(state, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := project.Init(t.Context(), root); err != nil {
				t.Fatal(err)
			}
			doc := toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
				Core: toolchain.Core{Source: "local", SourceRef: filepath.Join(root, "fixture"),
					Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: strings.Repeat("0", 64)}}
			if err := toolchain.Create(root, doc); err != nil {
				t.Fatal(err)
			}
			bundle := testWebUIBundle(t)
			if name == "shared source" {
				for path, mode := range map[string]os.FileMode{
					bundle:                                  0o775,
					filepath.Join(bundle, "manifest.json"):  0o664,
					filepath.Join(bundle, "teamup-fixture"): 0o775,
				} {
					if err := os.Chmod(path, mode); err != nil {
						t.Fatal(err)
					}
				}
			}
			installed, err := plugininstall.InstallLocal(t.Context(), root, bundle)
			if err != nil {
				t.Fatalf("install Web UI: %v", err)
			}
			if name == "shared installed bundle" {
				published := filepath.Dir(installed.ManifestPath)
				for path, mode := range map[string]os.FileMode{
					filepath.Join(state, "programs"):            0o775,
					filepath.Join(state, "programs", "plugins"): 0o775,
					published:              0o775,
					installed.ManifestPath: 0o664,
					filepath.Join(published, "teamup-fixture"): 0o775,
				} {
					if err := os.Chmod(path, mode); err != nil {
						t.Fatal(err)
					}
				}
				replayed, err := plugininstall.InstallLocal(t.Context(), root, bundle)
				if err != nil || replayed.Changed || replayed.ManifestPath != installed.ManifestPath {
					t.Fatalf("repeat Web UI install = %+v, %v", replayed, err)
				}
			}
			pin, err := toolchain.Read(root)
			if err != nil || pin.Plugins["teamup.webui"].Manifest == "" {
				t.Fatalf("Web UI selection = %+v, error = %v", pin.Plugins, err)
			}
			if _, err := plugins.LoadManifest(installed.ManifestPath); err != nil {
				t.Fatalf("load installed Web UI: %v", err)
			}
			if name == "shared state directory" {
				if info, err := os.Stat(state); err != nil || info.Mode().Perm() != 0o755 {
					t.Fatalf("install changed .teamup mode: %v, %v", info, err)
				}
			}
		})
	}
}

func testWebUIBundle(t *testing.T) string {
	t.Helper()
	bundle := t.TempDir()
	_, fixture := sourceBundleFixture(t, `"executable": "teamup-fixture"`)
	fixture = strings.ReplaceAll(fixture, "teamup.fixture", "teamup.webui")
	for _, file := range []struct {
		name, data string
		mode       os.FileMode
	}{
		{"manifest.json", fixture, 0o600},
		{"teamup-fixture", "#!/bin/sh\nexit 0\n", 0o700},
		{"THIRD_PARTY_NOTICES.txt", "notices\n", 0o600},
	} {
		if err := os.WriteFile(filepath.Join(bundle, file.name), []byte(file.data), file.mode); err != nil {
			t.Fatal(err)
		}
	}
	return bundle
}
