package main

import (
	"fmt"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFollowedInfoSeesALinkedPluginFolderAsAFolder(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "plugin")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(folder, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if !followedInfo(link, info).IsDir() {
		t.Fatal("a link to a folder was not treated as a folder")
	}
	dangling := filepath.Join(dir, "dangling")
	if err := os.Symlink(filepath.Join(dir, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Lstat(dangling)
	if followedInfo(dangling, info).IsDir() {
		t.Fatal("a link that leads nowhere was treated as a folder")
	}
}

func TestPluginSourceManifestFollowsLinkedMembers(t *testing.T) {
	program := toolchain.ProgramName("demo")
	manifest := `{"manifest_version":%d,"plugin_id":"fixture.service","component_kind":"service","display_name":"Fixture","plugin_version":"1.0.0","protocol":{"min":%d,"max":%d},"entrypoint":{"executable":"bin/%s","arguments":[]},"operations":[]}`
	manifest = fmt.Sprintf(manifest, plugins.ManifestVersion, plugins.PluginProtocolVersion, plugins.PluginProtocolVersion, program)
	build := func(t *testing.T, name string) (folder, outside string) {
		t.Helper()
		base := t.TempDir()
		folder = filepath.Join(base, name)
		outside = filepath.Join(base, "outside")
		for _, d := range []string{filepath.Join(folder, "bin"), outside} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(folder, "manifest.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "bin", program), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return folder, outside
	}
	moveOut := func(t *testing.T, path, outside string) {
		t.Helper()
		target := filepath.Join(outside, filepath.Base(path))
		if err := os.Rename(path, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	t.Run("plain folder", func(t *testing.T) {
		folder, _ := build(t, "plugin")
		if _, err := loadPluginSourceManifest(folder); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("linked manifest", func(t *testing.T) {
		folder, outside := build(t, "plugin")
		moveOut(t, filepath.Join(folder, "manifest.json"), outside)
		if _, err := loadPluginSourceManifest(folder); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("linked program", func(t *testing.T) {
		folder, outside := build(t, "plugin")
		moveOut(t, filepath.Join(folder, "bin", program), outside)
		if _, err := loadPluginSourceManifest(folder); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("linked folder", func(t *testing.T) {
		folder, outside := build(t, "plugin")
		moveOut(t, folder, outside)
		if _, err := loadPluginSourceManifest(folder); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("link that leads nowhere", func(t *testing.T) {
		base := t.TempDir()
		link := filepath.Join(base, "gone")
		if err := os.Symlink(filepath.Join(base, "missing"), link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		_, err := loadPluginSourceManifest(link)
		if err == nil || !strings.Contains(err.Error(), "leads nowhere") {
			t.Fatalf("got %v", err)
		}
	})
}
