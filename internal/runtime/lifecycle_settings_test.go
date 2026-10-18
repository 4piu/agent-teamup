//go:build linux

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/storage"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func lifecycleFixture(t *testing.T, field string) (LifecycleSettings, string) {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, "config.json")
	body := `{"format_version":1,"on_demand":true` + field + `,"idle_timeout_ms":12345}`
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return LifecycleSettings{ConfigPath: p, LockPath: filepath.Join(d, "lifecycle.lock")}, p
}
func TestLifecycleSettingsStatesAndCAS(t *testing.T) {
	for _, tc := range []struct{ name, field, state, value, source, stored string }{
		{"default", "", "valid", "last_state", "default", ""},
		{"config off", `,"agents_after_server_restart":"off"`, "valid", "off", "config", ""},
		{"config last state", `,"agents_after_server_restart":"last_state"`, "valid", "last_state", "config", ""},
		{"config on", `,"agents_after_server_restart":"on"`, "valid", "on", "config", ""},
		{"invalid string", `,"agents_after_server_restart":"sometimes"`, "invalid", "", "", `"sometimes"`},
		{"invalid null", `,"agents_after_server_restart":null`, "invalid", "", "", "null"},
		{"invalid number", `,"agents_after_server_restart":3`, "invalid", "", "", "3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := lifecycleFixture(t, tc.field)
			got, err := s.Get(context.Background())
			if err != nil || got.State != tc.state || got.Value != tc.value || got.Source != tc.source || string(got.Stored) != tc.stored {
				t.Fatalf("state=%+v err=%v", got, err)
			}
		})
	}
	for _, invalid := range []struct {
		field    string
		expected json.RawMessage
	}{
		{`,"agents_after_server_restart":null`, json.RawMessage(`null`)},
		{`,"agents_after_server_restart":"sometimes"`, json.RawMessage(`"sometimes"`)},
	} {
		s, path := lifecycleFixture(t, invalid.field)
		if _, err := s.CompareAndSet(context.Background(), invalid.expected, "on"); err != nil {
			t.Fatal(err)
		}
		state, err := s.Get(context.Background())
		if err != nil || state.Value != "on" || state.Source != "config" {
			t.Fatalf("state=%+v err=%v", state, err)
		}
		if data, err := os.ReadFile(path); err != nil || !bytes.Contains(data, []byte(`"agents_after_server_restart":"on"`)) {
			t.Fatalf("repair=%s err=%v", data, err)
		}
	}
	s, p := lifecycleFixture(t, `,"agents_after_server_restart":3`)
	if _, err := s.CompareAndSet(context.Background(), json.RawMessage(`"3"`), "off"); err == nil {
		t.Fatal("string matched number")
	}
	if _, err := s.CompareAndSet(context.Background(), json.RawMessage(`3`), "off"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if !bytesContains(b, []byte(`"idle_timeout_ms":12345`)) {
		t.Fatalf("other field lost: %s", b)
	}
	read := agentsAfterServerRestartReader(p)
	if got, err := read(); err != nil || got != "off" {
		t.Fatalf("shutdown choice=%q err=%v", got, err)
	}
}
func TestLifecycleSettingsUnavailableShapes(t *testing.T) {
	for _, content := range []string{`{"format_version":`, `[]`, `{"format_version":1,"on_demand":true,"unknown":1}`} {
		s, path := lifecycleFixture(t, "")
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(context.Background()); !errors.Is(err, httpapi.ErrConfigUnavailable) {
			t.Fatalf("content=%s err=%v", content, err)
		}
	}
}

func TestLifecycleSettingsUnavailableAndCancelledLockDoNotWrite(t *testing.T) {
	s, p := lifecycleFixture(t, "")
	bad := []byte(`{"format_version":`)
	if err := os.WriteFile(p, bad, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(context.Background()); !errors.Is(err, httpapi.ErrConfigUnavailable) {
		t.Fatalf("err=%v", err)
	}
	if _, err := s.CompareAndSet(context.Background(), json.RawMessage(`"last_state"`), "on"); !errors.Is(err, httpapi.ErrConfigUnavailable) {
		t.Fatalf("err=%v", err)
	}
	after, _ := os.ReadFile(p)
	if string(after) != string(bad) {
		t.Fatal("unavailable rewritten")
	}
	s, p = lifecycleFixture(t, "")
	held, err := localruntime.AcquireLifecycleLock(context.Background(), s.LockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err = s.CompareAndSet(ctx, json.RawMessage(`"last_state"`), "on"); !errors.Is(err, httpapi.ErrLifecycleBusy) {
		t.Fatalf("err=%v", err)
	}
	state, _ := s.Get(context.Background())
	if state.Value != "last_state" {
		t.Fatal("cancelled write")
	}
	_ = p
}
func bytesContains(b, sub []byte) bool {
	for i := 0; i+len(sub) <= len(b); i++ {
		if string(b[i:i+len(sub)]) == string(sub) {
			return true
		}
	}
	return false
}

func TestLifecycleSettingsConcurrentValidChangeReturnsCurrent(t *testing.T) {
	s, path := lifecycleFixture(t, "")
	if _, err := s.Get(context.Background()); err != nil {
		t.Fatal(err)
	}
	changed := `{"format_version":1,"on_demand":true,"agents_after_server_restart":"on","idle_timeout_ms":12345}`
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := s.CompareAndSet(context.Background(), json.RawMessage(`"last_state"`), "off")
	var stale *httpapi.SettingChangedError
	if !errors.As(err, &stale) || stale.Current.State != "valid" || stale.Current.Value != "on" || stale.Current.Source != "config" {
		t.Fatalf("err=%v stale=%+v", err, stale)
	}
	state, _ := s.Get(context.Background())
	if state.Value != "on" {
		t.Fatal("stale CAS wrote")
	}
}

func TestLifecycleSettingsConcurrentValidToInvalidReturnsExactCurrent(t *testing.T) {
	s, path := lifecycleFixture(t, "")
	if state, err := s.Get(context.Background()); err != nil || state.Value != "last_state" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	changed := []byte(`{"format_version":1,"on_demand":true,"agents_after_server_restart":3,"idle_timeout_ms":12345}`)
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	_, err := s.CompareAndSet(context.Background(), json.RawMessage(`"last_state"`), "off")
	var stale *httpapi.SettingChangedError
	if !errors.As(err, &stale) || stale.Current.State != "invalid" || string(stale.Current.Stored) != "3" {
		t.Fatalf("err=%v current=%+v", err, stale)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(after, changed) {
		t.Fatalf("file changed: %s", after)
	}
}

func TestLifecycleSettingsUnsafeModeIsUnavailableAndUnchanged(t *testing.T) {
	s, path := lifecycleFixture(t, "")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if _, err := s.Get(context.Background()); !errors.Is(err, httpapi.ErrConfigUnavailable) {
		t.Fatalf("get err=%v", err)
	}
	if _, err := s.CompareAndSet(context.Background(), json.RawMessage(`"last_state"`), "on"); !errors.Is(err, httpapi.ErrConfigUnavailable) {
		t.Fatalf("put err=%v", err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(after, before) {
		t.Fatal("unsafe config rewritten")
	}
}

func TestLifecycleSettingsCLIWriteBetweenGetAndPUTIsChanged(t *testing.T) {
	selected, err := Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	setting := LifecycleSettings{ConfigPath: filepath.Join(paths.ConfigDir, "config.json"), LockPath: paths.LifecycleLock}
	before, err := setting.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetAgentsAfterServerRestart(context.Background(), selected.Root, "on"); err != nil {
		t.Fatal(err)
	}
	_, err = setting.CompareAndSet(context.Background(), json.RawMessage(`"`+before.Value+`"`), "off")
	var stale *httpapi.SettingChangedError
	if !errors.As(err, &stale) || stale.Current.State != "valid" || stale.Current.Value != "on" {
		t.Fatalf("err=%v current=%+v", err, stale)
	}
}

func TestLifecycleSettingsPUTFeedsCaptureShutdownChoice(t *testing.T) {
	selected, err := Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(paths.ConfigDir, "config.json")
	setting := LifecycleSettings{ConfigPath: configPath, LockPath: paths.LifecycleLock}
	if _, err := setting.CompareAndSet(context.Background(), json.RawMessage(`"last_state"`), "on"); err != nil {
		t.Fatal(err)
	}
	document := toolchain.Document{
		FormatVersion: toolchain.FormatVersion,
		Platform:      toolchain.Platform,
		Core: toolchain.Core{
			Source:           "local",
			Version:          "test",
			Commit:           "test",
			BuildTime:        "test",
			ExecutableSHA256: strings.Repeat("0", 64),
		},
		Plugins: map[string]toolchain.Plugin{},
	}
	if err := toolchain.Create(selected.Root, document); err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(selected.Binding.ProjectID, filepath.Join(selected.Root, ".teamup", "data", "capture.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry, err := plugins.NewProjectRegistry(selected.Root, plugins.NewProjectReferenceChecker(selected.Root, selected.Binding.ProjectID))
	if err != nil {
		t.Fatal(err)
	}
	repository, err := plugins.NewProjectRepository(store, registry, "instance-capture-setting", plugins.ProjectRepositoryConfig{
		AgentsAfterServerRestart: agentsAfterServerRestartReader(configPath),
		OnSettingFailure: func(err error) {
			t.Fatalf("read shutdown setting: %v", err)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := repository.CaptureShutdownChoice(); got != plugins.AgentsOn {
		t.Fatalf("shutdown choice=%q", got)
	}
}
