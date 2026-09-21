package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func privateFixture(t *testing.T) (string, string, string, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(root, "token")
	token := "highly-secret-bot-token"
	if err := os.WriteFile(tokenPath, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "bridge.json")
	document := fmt.Sprintf(`{"format_version":1,"discord_guild_id":"1","discord_channel_id":"2","discord_owner_user_id":"3","bot_token_path":%q,"state_directory":%q}`, tokenPath, state)
	if err := os.WriteFile(configPath, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	return configPath, tokenPath, state, token
}

func TestLoadAndReadToken(t *testing.T) {
	configPath, tokenPath, state, token := privateFixture(t)
	document, err := Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if document.StateDirectory != state || document.DatabasePath() != filepath.Join(state, StateDatabaseName) {
		t.Fatalf("unexpected paths: %#v", document)
	}
	got, err := ReadBotToken(tokenPath)
	if err != nil || got != token {
		t.Fatalf("token read = %q, %v", got, err)
	}
}

func TestLoadRejectsDuplicateUnknownAndUnsafeFiles(t *testing.T) {
	configPath, tokenPath, state, token := privateFixture(t)
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	duplicate := strings.Replace(string(data), `"format_version":1`, `"format_version":1,"format_version":1`, 1)
	if err := os.WriteFile(configPath, []byte(duplicate), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configPath); err == nil {
		t.Fatal("duplicate configuration field was accepted")
	}
	unknown := strings.Replace(string(data), `"format_version":1`, `"format_version":1,"unknown":true`, 1)
	if err := os.WriteFile(configPath, []byte(unknown), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configPath); err == nil {
		t.Fatal("unknown configuration field was accepted")
	}
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(configPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configPath); err == nil {
		t.Fatal("unsafe configuration mode was accepted")
	}
	if err := os.Chmod(configPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tokenPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configPath); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("unsafe token error = %v", err)
	}
	if err := os.Chmod(tokenPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configPath); err == nil {
		t.Fatal("unsafe state mode was accepted")
	}
}

func TestLoadRejectsConfigTokenAndStateSymlinks(t *testing.T) {
	configPath, tokenPath, state, _ := privateFixture(t)
	configLink := filepath.Join(filepath.Dir(configPath), "config-link")
	if err := os.Symlink(configPath, configLink); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configLink); err == nil {
		t.Fatal("configuration symlink was accepted")
	}
	tokenLink := filepath.Join(filepath.Dir(configPath), "token-link")
	if err := os.Symlink(tokenPath, tokenLink); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(configPath)
	data = []byte(strings.Replace(string(data), tokenPath, tokenLink, 1))
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configPath); err == nil {
		t.Fatal("token symlink was accepted")
	}
	data = []byte(strings.Replace(string(data), tokenLink, tokenPath, 1))
	stateLink := filepath.Join(filepath.Dir(configPath), "state-link")
	if err := os.Symlink(state, stateLink); err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), state, stateLink, 1))
	if err := os.WriteFile(configPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configPath); err == nil {
		t.Fatal("state symlink was accepted")
	}
}
