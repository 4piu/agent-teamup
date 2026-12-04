//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
)

const (
	runtimeMemberA = "mem_00000000000000000000000000"
	runtimeMemberB = "mem_00000000000000000000000004"
)

func memberFile(overrides string) string {
	return `{"format_version":2,` + overrides + `}`
}

type memberRoom struct {
	configDir  string
	room       *roomConfig
	store      *storage.Store
	repository *chat.Repository
	boot       chat.BootstrapResult
}

func newMemberRoom(t *testing.T, files map[string]string) *memberRoom {
	t.Helper()
	configDir := t.TempDir()
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2}`)
	for name, text := range files {
		writeConfigFile(t, configDir, name, text)
	}
	room, err := openRoomConfig(configFolder(configDir))
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(runtimeTestProjectID, filepath.Join(t.TempDir(), "state", "room.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	room.attachMembers(store)
	manager, err := session.NewManager("runtime-member-test", session.Config{})
	if err != nil {
		t.Fatal(err)
	}
	repository, err := chat.New(context.Background(), store, manager, chat.Config{
		SettingsHolder: room.holder, Instructions: providerInstructions{provider: room.provider},
		OnMemberDismissed: room.memberDismissed,
	})
	if err != nil {
		t.Fatal(err)
	}
	boot, err := repository.BootstrapProject(context.Background(), "Owner", "")
	if err != nil {
		t.Fatal(err)
	}
	room.repository = repository
	return &memberRoom{configDir: configDir, room: room, store: store, repository: repository, boot: boot}
}

func (m *memberRoom) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := m.store.DB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (m *memberRoom) effective(t *testing.T, id string) settings.Snapshot {
	t.Helper()
	return m.room.snapshotFor(id)
}

// An override-only change tells that member alone, with that member's own new
// revision and sections, and sends no room-wide event; another member's
// revision is untouched.
func TestAnOverrideOnlyReloadIsAddressedToThatMemberAlone(t *testing.T) {
	m := newMemberRoom(t, nil)
	a := m.boot.Human.ID
	bBefore := m.effective(t, runtimeMemberB).Revision
	writeConfigFile(t, m.configDir, "members/"+a+".json", memberFile(`"normal_delay_ms":2000`))
	result := m.room.Reload(context.Background())
	if !result.Applied || len(result.Problems) != 0 {
		t.Fatalf("reload = %+v", result)
	}
	if got := m.count(t, "SELECT count(*) FROM durable_events WHERE event_type='config.changed'"); got != 1 {
		t.Fatalf("config.changed events = %d, want only A's", got)
	}
	want := m.effective(t, a)
	if want.Values.NormalDelayMS != 2000 {
		t.Fatalf("A effective = %+v", want)
	}
	if got := m.count(t, "SELECT count(*) FROM durable_events WHERE event_type='config.changed' AND target_member_id=?", a); got != 1 {
		t.Fatal("A's event is not addressed to A")
	}
	if m.effective(t, runtimeMemberB).Revision != bBefore {
		t.Fatal("B's revision moved")
	}
}

// A room-wide change that also changes a member's values sends both events:
// the room-wide one with the folder revision, and the member's own.
func TestARoomWideChangeAlsoTellsAMemberWhoseValuesChanged(t *testing.T) {
	m := newMemberRoom(t, nil)
	a := m.boot.Human.ID
	writeConfigFile(t, m.configDir, "members/"+a+".json", memberFile(`"normal_delay_ms":2000`))
	m.room.Reload(context.Background())
	before := m.count(t, "SELECT count(*) FROM durable_events WHERE event_type='config.changed'")
	writeConfigFile(t, m.configDir, "settings.json", `{"format_version":2,"low_delay_ms":9000}`)
	if result := m.room.Reload(context.Background()); !result.Applied {
		t.Fatalf("reload = %+v", result)
	}
	if got := m.count(t, "SELECT count(*) FROM durable_events WHERE event_type='config.changed'") - before; got != 2 {
		t.Fatalf("events = %d, want the room-wide one and A's", got)
	}
	if got := m.count(t, "SELECT count(*) FROM durable_events WHERE event_type='config.changed' AND target_member_id IS NULL AND target_service_id IS NULL"); got != 1 {
		t.Fatal("the room-wide event is missing")
	}
}

// Phase 2 of a start never refuses: an unknown ID's file stays on disk, is
// left out of the loaded state and applies nothing.
func TestStartLeavesAnUnknownMembersFileOutAndOnDisk(t *testing.T) {
	file := "members/" + runtimeMemberB + ".json"
	m := newMemberRoom(t, map[string]string{file: memberFile(`"normal_delay_ms":2000`)})
	if _, ok := m.room.provider.Current().Members[runtimeMemberB]; ok {
		t.Fatal("an unknown member's overrides are loaded")
	}
	if _, err := os.Stat(filepath.Join(configFolder(m.configDir), file)); err != nil {
		t.Fatalf("the file was touched: %v", err)
	}
	if m.effective(t, runtimeMemberB).Values.NormalDelayMS == 2000 {
		t.Fatal("an unknown member's overrides apply")
	}
}

// Startup excludes a defective member override and retains its diagnostic.
func TestABrokenMemberFileWarnsInPhaseOne(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, configDir, "settings.json", `{"format_version":2}`)
	writeConfigFile(t, configDir, "members/"+runtimeMemberA+".json", `{"format_version":2,"normal_delay_ms":99999999}`)
	room, err := openRoomConfig(configFolder(configDir))
	if err != nil {
		t.Fatal(err)
	}
	if len(room.provider.Current().Members) != 0 || len(room.provider.Current().Problems) != 1 {
		t.Fatalf("bad override not excluded with diagnostic: %+v", room.provider.Current())
	}
}

// The dismissal hook removes the member's file, and works for a member that no
// longer exists.
func TestMemberDismissedRemovesTheOverrideFile(t *testing.T) {
	m := newMemberRoom(t, nil)
	file := filepath.Join(configFolder(m.configDir), "members", m.boot.Human.ID+".json")
	writeConfigFile(t, m.configDir, "members/"+m.boot.Human.ID+".json", memberFile(`"normal_delay_ms":2000`))
	m.room.Reload(context.Background())
	m.room.memberDismissed(m.boot.Human.ID)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("file still there: %v", err)
	}
	m.room.memberDismissed(m.boot.Human.ID)
}

// GET /v1/config answers for its caller: an agent reads its own effective
// values and revision, the operator the folder's.
func TestConfigDocumentAnswersForItsCaller(t *testing.T) {
	m := newMemberRoom(t, nil)
	a := m.boot.Human.ID
	writeConfigFile(t, m.configDir, "members/"+a+".json", memberFile(`"normal_delay_ms":2000`))
	m.room.Reload(context.Background())
	folder := m.room.Document(context.Background(), "")
	if folder.FilesEdited == nil || *folder.FilesEdited {
		t.Fatal("loaded folder must report files_edited=false")
	}
	writeConfigFile(t, m.configDir, "settings.json", `{"format_version":2,"excerpt_bytes":777}`)
	edited := m.room.Document(context.Background(), "")
	if edited.FilesEdited == nil || !*edited.FilesEdited {
		t.Fatal("edited folder must report files_edited=true")
	}

	agent := m.room.Document(context.Background(), a)
	other := m.room.Document(context.Background(), runtimeMemberB)
	if folder.Revision != m.room.provider.Current().Revision || agent.Revision != m.effective(t, a).Revision || agent.Revision == folder.Revision {
		t.Fatalf("revisions: folder %s, agent %s", folder.Revision, agent.Revision)
	}
	if other.Revision != m.effective(t, runtimeMemberB).Revision {
		t.Fatalf("another member's revision = %s", other.Revision)
	}
	value := func(document httpapi.ConfigDocument) any {
		for _, entry := range document.Entries {
			if entry.Key == "normal_delay_ms" {
				return entry.Running
			}
		}
		return nil
	}
	if value(agent) != int64(2000) || value(folder) == int64(2000) || value(other) == int64(2000) {
		t.Fatalf("running normal_delay_ms: agent %v folder %v other %v", value(agent), value(folder), value(other))
	}
	if folder.Members[a]["normal_delay_ms"] != 2000 || agent.Members != nil || agent.FilesEdited != nil {
		t.Fatalf("members: folder %v agent %v", folder.Members, agent.Members)
	}
}

// Only "no such row" means "not a member"; a database error is reported as a
// failed check.
func TestReloadWithAnUnreadableDatabaseDoesNotSayNotAMember(t *testing.T) {
	m := newMemberRoom(t, nil)
	writeConfigFile(t, m.configDir, "members/"+m.boot.Human.ID+".json", memberFile(`"normal_delay_ms":2000`))
	if err := m.store.Close(); err != nil {
		t.Fatal(err)
	}
	result := m.room.Reload(context.Background())
	if result.Applied || len(result.Problems) != 1 || strings.Contains(result.Problems[0].String(), "not a member") ||
		!strings.Contains(result.Problems[0].String(), "could not check") {
		t.Fatalf("reload = %+v", result)
	}
}

// PAGETIDY U-1: the production document carries the six display fields on
// every entry, null rather than absent, in the table's order, for the
// operator (the service shares that path) and for an agent.
func TestConfigDocumentCarriesDisplayFields(t *testing.T) {
	m := newMemberRoom(t, nil)
	fields := []string{"label", "group", "unit", "minimum", "maximum", "never_value"}
	for name, memberID := range map[string]string{"operator": "", "agent": m.boot.Human.ID} {
		document := m.room.Document(context.Background(), memberID)
		raw, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			Entries []map[string]json.RawMessage `json:"entries"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		expected := configprovider.EntriesOf(configprovider.DefaultRoom())
		if len(decoded.Entries) != len(expected) {
			t.Fatalf("%s: %d entries, want %d", name, len(decoded.Entries), len(expected))
		}
		// AT-500 A-1, S-2: shown_with is on every entry, the switch's key for
		// the four dependants and an explicit null for the rest.
		dependants := map[string]string{"idle_timeout_ms": "on_demand", "idle_reminder_after_ms": "idle_reminder",
			"idle_notice_after_ms": "idle_notice", "usage_warn_percent": "usage_warning"}
		for _, entry := range decoded.Entries {
			var key string
			_ = json.Unmarshal(entry["key"], &key)
			want := "null"
			if switchKey, ok := dependants[key]; ok {
				want = `"` + switchKey + `"`
			}
			if got, ok := entry["shown_with"]; !ok || string(got) != want {
				t.Errorf("%s: %s shown_with = %s, want %s", name, key, got, want)
			}
		}
		for i, entry := range decoded.Entries {
			for _, field := range fields {
				if _, ok := entry[field]; !ok {
					t.Errorf("%s: entry %d has no %q", name, i, field)
				}
			}
			var key, label, group, unit string
			_ = json.Unmarshal(entry["key"], &key)
			_ = json.Unmarshal(entry["label"], &label)
			_ = json.Unmarshal(entry["group"], &group)
			_ = json.Unmarshal(entry["unit"], &unit)
			want := expected[i]
			if key != want.Key || label != want.Label || group != want.Group || unit != want.Unit {
				t.Errorf("%s: entry %d = %s/%s/%s/%s, want %s/%s/%s/%s", name, i, key, label, group, unit, want.Key, want.Label, want.Group, want.Unit)
			}
			for field, bound := range map[string]*int64{"minimum": want.Minimum, "maximum": want.Maximum, "never_value": want.Never} {
				wantText := "null"
				if bound != nil {
					wantText = strconv.FormatInt(*bound, 10)
				}
				if string(entry[field]) != wantText {
					t.Errorf("%s: %s %s = %s, want %s", name, key, field, entry[field], wantText)
				}
			}
		}
	}
}
