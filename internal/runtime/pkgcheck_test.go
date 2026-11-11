//go:build linux

package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestPKGCHECKRoomLoadRecordsOneEvent(t *testing.T) {
	root := t.TempDir()
	binding, err := project.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(root, toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Core: toolchain.Core{Source: "local", SourceRef: root, Version: "test", Commit: "test", BuildTime: "test", ExecutableSHA256: strings.Repeat("0", 64)}}); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, ".teamup", "config")
	room, err := openRoomConfig(folder)
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(binding.Binding.ProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	manager, err := session.NewManager("pkgcheck-config-test", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := chat.New(context.Background(), store, manager, chat.Config{SettingsHolder: room.holder, Instructions: providerInstructions{provider: room.provider}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.BootstrapProject(context.Background(), "Owner", ""); err != nil {
		t.Fatal(err)
	}
	room.repository = repo
	room.retryBlocked = func(context.Context) map[string]error {
		t.Error("plugin load retried blocked hosts while provider notification was locked")
		return nil
	}
	bundle := t.TempDir()
	files := map[string]string{
		"manifest.json": fmt.Sprintf(`{"manifest_version":2,"plugin_id":"fixture.pkgcheck","component_kind":"service","display_name":"Fixture","plugin_version":"1.0.0","protocol":{"min":%d,"max":%d},"entrypoint":{"executable":"fixture","arguments":[]},"operations":[]}`, plugins.PluginProtocolVersion, plugins.PluginProtocolVersion),
		"fixture":       "#!/bin/sh\nexit 0\n", "THIRD_PARTY_NOTICES.txt": "fixture",
		"config-defaults/settings.json": `{"state_dir":"default"}`,
	}
	for name, data := range files {
		full := filepath.Join(bundle, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0600)
		if name == "fixture" {
			mode = 0700
		}
		if err := os.WriteFile(full, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := plugininstall.InstallLocal(context.Background(), root, bundle); err != nil {
		t.Fatal(err)
	}
	room.loadInstalledPlugin("fixture.pkgcheck")
	if err := room.loadPlugin("fixture.pkgcheck"); err != nil {
		t.Fatal(err)
	}
	document := room.Document(context.Background(), "")
	if document.FilesEdited == nil || *document.FilesEdited || string(document.Plugins["fixture.pkgcheck"]) != `{"state_dir":"default"}` {
		t.Fatalf("document: %+v", document)
	}
	var count int
	if err := store.DB().QueryRow("SELECT count(*) FROM durable_events WHERE event_type='config.changed'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("config.changed events = %d", count)
	}
	if got := room.pluginConfig("fixture.pkgcheck"); got.Revision != document.Revision || string(got.Sections["plugin"]) != `{"state_dir":"default"}` {
		t.Fatalf("start config: %+v", got)
	}
}
