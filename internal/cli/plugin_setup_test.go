package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscordGuidedSetupWritesPrivateActiveFilesWithoutEchoingToken(t *testing.T) {
	root := t.TempDir()
	active := filepath.Join(root, "plugin-config", discordBridgePluginID, "active")
	source := filepath.Join(root, "source-token")
	if err := os.WriteFile(source, []byte("private-test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var output, diagnostic bytes.Buffer
	input := strings.NewReader("123\n456\n789\n" + source + "\n")
	if code := runDiscordSetup(active, input, &output, &diagnostic); code != ExitOK {
		t.Fatalf("setup exit=%d diagnostic=%q", code, diagnostic.String())
	}
	if strings.Contains(output.String(), "private-test-token") || strings.Contains(diagnostic.String(), "private-test-token") {
		t.Fatal("token leaked to routine output")
	}
	path := filepath.Join(active, "config.json")
	if err := validateDiscordSetup(path); err != nil {
		t.Fatalf("saved config invalid: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document discordSetupDocument
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document.FormatVersion != 1 || document.GuildID != "123" || document.ChannelID != "456" || document.OwnerID != "789" || document.TokenPath != filepath.Join(active, "bot-token") || document.StateDirectory != filepath.Join(active, "state") {
		t.Fatalf("configuration = %#v", document)
	}
	for _, name := range []string{"config.json", "bot-token"} {
		info, err := os.Stat(filepath.Join(active, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o", name, info.Mode().Perm())
		}
	}
}

func TestDiscordSetupRejectsSymlinkTokenWithoutCreatingActiveFiles(t *testing.T) {
	root := t.TempDir()
	active := filepath.Join(root, "active")
	source := filepath.Join(root, "source-token")
	link := filepath.Join(root, "linked-token")
	if err := os.WriteFile(source, []byte("private-test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, link); err != nil {
		t.Fatal(err)
	}
	var output, diagnostic bytes.Buffer
	if code := runDiscordSetup(active, strings.NewReader("123\n456\n789\n"+link+"\n"), &output, &diagnostic); code == ExitOK {
		t.Fatal("symlink token was accepted")
	}
	if _, err := os.Lstat(active); !os.IsNotExist(err) {
		t.Fatalf("unsafe setup created active directory: %v", err)
	}
}
