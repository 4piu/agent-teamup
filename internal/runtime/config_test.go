//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
)

func TestDormantProbeStatusWarnsWhenItsSettingFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		interval     time.Duration
		warning      bool
	}{
		{"wrong type", `"dormant_probe_interval_ms":"bad"`, 2 * time.Second, true},
		{"out of range", `"dormant_probe_interval_ms":0`, 2 * time.Second, true},
		{"unrelated warning preserves valid interval", `"dormant_probe_interval_ms":2750,"excerpt_bytes":"bad"`, 2750 * time.Millisecond, false},
		{"valid default", `"dormant_probe_interval_ms":2000`, 2 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, err := project.Init(context.Background(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeConfigFile(t, filepath.Join(selected.Root, ".teamup"), "settings.json", `{"format_version":2,`+tc.fields+`}`)
			interval, warning, err := DormantProbeIntervalStatus(selected.Root)
			if err != nil || interval != tc.interval || warning != tc.warning {
				t.Fatalf("interval=%s warning=%v err=%v; want %s, %v", interval, warning, err, tc.interval, tc.warning)
			}
		})
	}
}

func writeConfigFile(t *testing.T, configDir, name, text string) {
	t.Helper()
	full := filepath.Join(configFolder(configDir), filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRetryBlockedHostReadsNewRunningSettings(t *testing.T) {
	m := newMemberRoom(t, nil)
	retried := false
	m.room.retryBlocked = func(context.Context) map[string]error {
		retried = true
		if got := m.room.holder.Get().ExcerptBytes; got != 500 {
			t.Errorf("retry saw stale running settings: %d", got)
		}
		return nil
	}
	writeConfigFile(t, m.configDir, "settings.json", `{"format_version":2,"excerpt_bytes":500}`)
	if result := m.room.Reload(context.Background()); !result.Applied || !retried {
		t.Fatalf("successful reload did not retry: %+v", result)
	}
}

func TestReadConfigDefaultsStrictnessAndEveryProblemLine(t *testing.T) {
	configDir := t.TempDir()
	// Missing folder: defaults, nothing created.
	config, err := readConfig(configDir)
	if err != nil || !config.OnDemand || config.Settings.IdleTimeoutMS != settings.Defaults().IdleTimeoutMS {
		t.Fatalf("defaults = %+v, %v", config, err)
	}
	if _, statErr := os.Stat(configFolder(configDir)); !os.IsNotExist(statErr) {
		t.Fatal("a read created the folder")
	}

	writeConfigFile(t, configDir, "settings.json", `{"format_version":2,"on_demand":false,"agents_after_server_restart":"on","excerpt_bytes":300,"jobs_running_per_owner":5}`)
	writeConfigFile(t, configDir, "instructions/room.md", "  \n")
	config, err = readConfig(configDir)
	if err != nil || config.Settings.ExcerptBytes != 300 {
		t.Fatalf("warning discarded valid configuration: %+v %v", config, err)
	}
	_, problems := checkRoomConfig(configFolder(configDir))
	text := ConfigProblems(problems).Error()
	for _, want := range []string{"settings.json: jobs_running_per_owner: was removed;", "instructions/room.md: has only whitespace", "agents_after_server_restart: retired;"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}

	writeConfigFile(t, configDir, "settings.json", `{"format_version":2,"on_demand":false,"agents_after_server_restart":"on","excerpt_bytes":300}`)
	if err := os.Remove(filepath.Join(configFolder(configDir), "instructions", "room.md")); err != nil {
		t.Fatal(err)
	}
	config, err = readConfig(configDir)
	if err != nil || config.OnDemand || config.Settings.ExcerptBytes != 300 || len(config.Revision) != 12 {
		t.Fatalf("read = %+v, %v", config, err)
	}
}

func TestWriteStoppedConfigValidatesWritesPrivatelyAndKeepsOtherKeys(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2,"excerpt_bytes":300}`)
	change, err := WriteStoppedConfig(configDir, "settings", map[string]json.RawMessage{"normal_delay_ms": json.RawMessage("1000")})
	if err != nil || len(change.Revision) != 12 {
		t.Fatalf("write = %+v, %v", change, err)
	}
	info, err := os.Stat(filepath.Join(configFolder(configDir), "settings.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info, err)
	}
	config, err := readConfig(configDir)
	if err != nil || config.Settings.NormalDelayMS != 1000 || config.Settings.ExcerptBytes != 300 {
		t.Fatalf("after write = %+v, %v", config, err)
	}
	before, _ := os.ReadFile(filepath.Join(configFolder(configDir), "settings.json"))
	if _, err := WriteStoppedConfig(configDir, "settings", map[string]json.RawMessage{"excerpt_bytes": json.RawMessage("1"), "normal_delay_ms": json.RawMessage("2000")}); err == nil || !strings.Contains(err.Error(), "settings.json: excerpt_bytes: must be between 64 and 16384") {
		t.Fatalf("invalid write = %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(configFolder(configDir), "settings.json"))
	if string(before) != string(after) {
		t.Fatal("a refused write changed the file")
	}
	if _, err := WriteStoppedConfig(configDir, "settings", map[string]json.RawMessage{"nope": json.RawMessage("1")}); err == nil || !strings.Contains(err.Error(), "settings.json: nope: unknown key") {
		t.Fatalf("unknown key = %v", err)
	}
}

// A reload applies live keys through the holder at once, keeps start-only
// keys at their running value, records a hand-edited instruction as a new
// revision, and appends exactly one config.changed event that wakes nobody.
func TestRoomConfigReloadAppliesLiveKeysAndRecordsOneEvent(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2}`)
	room, err := openRoomConfig(configFolder(configDir))
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(runtimeTestProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	manager, err := session.NewManager("runtime-config-test", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repository, err := chat.New(context.Background(), store, manager, chat.Config{SettingsHolder: room.holder, Instructions: providerInstructions{provider: room.provider}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.BootstrapProject(context.Background(), "Owner", ""); err != nil {
		t.Fatal(err)
	}
	room.repository = repository
	count := func(query string) int {
		var n int
		if err := store.DB().QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	writeConfigFile(t, configDir, "settings.json", `{"format_version":2,"excerpt_bytes":300,"idle_timeout_ms":1200000,"allow_dismissed_rejoin":true}`)
	writeConfigFile(t, configDir, "instructions/room.md", "be brief")
	result := room.Reload(context.Background())
	if !result.Applied || len(result.Problems) != 0 {
		t.Fatalf("reload = %+v", result)
	}
	live := room.holder.Get()
	if live.ExcerptBytes != 300 {
		t.Fatalf("live key not applied: %+v", live)
	}
	if live.IdleTimeoutMS != settings.Defaults().IdleTimeoutMS {
		t.Fatalf("start-only key changed in the running holder: %d", live.IdleTimeoutMS)
	}
	instruction, err := repository.RoomInstructions(context.Background())
	if err != nil || instruction.Revision != 1 || instruction.Text != "be brief" {
		t.Fatalf("instruction = %+v, %v", instruction, err)
	}
	if got := count("SELECT count(*) FROM durable_events WHERE event_type = 'config.changed'"); got != 1 {
		t.Fatalf("config.changed events = %d", got)
	}
	if got := count("SELECT count(*) FROM mailbox_entries") + count("SELECT count(*) FROM mailbox_notices"); got != 0 {
		t.Fatalf("a reload created %d mailbox rows", got)
	}
	if again := room.Reload(context.Background()); again.Applied || len(again.Problems) != 0 {
		t.Fatalf("second reload = %+v", again)
	}
	if got := count("SELECT count(*) FROM durable_events WHERE event_type = 'config.changed'"); got != 1 {
		t.Fatalf("an unchanged reload sent an event (%d)", got)
	}
	// A refused reload applies nothing and sends nothing.
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2,"excerpt_bytes":1}`)
	if refused := room.Reload(context.Background()); refused.Applied || len(refused.Problems) != 1 || room.holder.Get().ExcerptBytes != 300 {
		t.Fatalf("refused reload = %+v", refused)
	}
	if got := count("SELECT count(*) FROM durable_events WHERE event_type = 'config.changed'"); got != 1 {
		t.Fatalf("a refused reload sent an event (%d)", got)
	}
	// The document reports saved and running for the start-only key.
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2,"excerpt_bytes":300,"idle_timeout_ms":1200000}`)
	room.Reload(context.Background())
	var pending bool
	for _, entry := range room.Document(context.Background(), "").Entries {
		if entry.Key == "idle_timeout_ms" {
			pending = entry.Pending && entry.Saved == int64(1200000) && entry.Running == int64(600000)
		}
	}
	if !pending {
		t.Fatal("idle_timeout_ms did not show saved 1200000, running 600000")
	}
}
