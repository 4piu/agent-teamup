package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func useTestConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	switch runtime.GOOS {
	case "windows":
		t.Setenv("AppData", dir)
	case "darwin":
		t.Setenv("HOME", dir)
	default:
		t.Setenv("XDG_CONFIG_HOME", dir)
	}
	path, err := channelSettingsPath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestChannelSetting(t *testing.T) {
	path := useTestConfig(t)
	var out bytes.Buffer
	if err := runChannel(nil, &out); err != nil || out.String() != "stable\n" {
		t.Fatalf("default channel: %q, %v", out.String(), err)
	}
	out.Reset()
	if err := runChannel([]string{"dev"}, &out); err != nil || out.String() != "Channel: dev. Run teamup update to move this computer to its newest release.\n" {
		t.Fatalf("set channel: %q, %v", out.String(), err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != `{"channel":"dev"}` {
		t.Fatalf("written settings: %s, %v", data, err)
	}
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("settings mode: %v, %v", info, err)
	}
	if code := runCommand([]string{"channel", "beta"}); code != 2 {
		t.Fatalf("invalid channel argument exited %d", code)
	}
	for _, bad := range []string{`{"channel":"beta"}`, `{"channel":"dev","extra":true}`, `{"channel":"dev","channel":"dev"}`, `{"Channel":"dev"}`, `{}`, `{"channel":"dev"}{}`} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readChannel(); err == nil || !strings.HasPrefix(err.Error(), path+": ") {
			t.Errorf("read %s: %v", bad, err)
		}
		if code := runCommand([]string{"channel"}); code != 4 {
			t.Errorf("read %s exited %d", bad, code)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Clean(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if code := runCommand([]string{"channel"}); code != 4 {
		t.Fatalf("unreadable channel exited %d", code)
	}
}
