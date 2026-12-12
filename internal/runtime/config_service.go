//go:build linux || darwin || windows

package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/internal/storage"
)

// roomConfig connects the configuration provider to the running room: the
// live settings holder, the instruction revisions and the config.changed
// event all follow a reload or write.
type roomConfig struct {
	projectRoot string
	provider    *configprovider.Provider
	holder      *settings.Holder
	// repository is set once the chat repository exists; changes that arrive
	// before then cannot happen, because the provider is only reachable
	// through the routes after start.
	repository *chat.Repository
	// serviceTargets names the services whose own sections these sections
	// touch; nil until the plugin repository exists.
	serviceTargets       func(ctx context.Context, sections []string) []string
	setConnectionTimeout func(time.Duration) error
	retryBlocked         func(context.Context) map[string]error
}

func (c *roomConfig) targets(sections []string) []string {
	if c.serviceTargets == nil {
		return nil
	}
	return c.serviceTargets(context.Background(), sections)
}

// providerInstructions serves instruction bodies from the provider's state.
type providerInstructions struct{ provider *configprovider.Provider }

func (p providerInstructions) Text(name string) (string, bool) {
	text, ok := p.provider.Current().Instructions[name]
	return text, ok
}

func (p providerInstructions) Write(name, text string) error {
	_, err := p.provider.WriteInstruction(name, text)
	return err
}

// openRoomConfig loads the folder and builds the live holder from the values
// the room runs with. Any problem stops the start with one line each.
func openRoomConfig(folder string) (*roomConfig, error) {
	config := &roomConfig{projectRoot: filepath.Dir(filepath.Dir(folder))}
	opts := hostSchemaOptions(folder)
	opts.OnChange = config.onChange
	provider, problems := configprovider.Open(folder, opts)
	if len(problems) > 0 {
		return nil, ConfigProblems(problems)
	}
	holder, err := settings.NewHolder(provider.Running().Room.Settings)
	if err != nil {
		return nil, err
	}
	config.provider, config.holder = provider, holder
	for _, problem := range provider.Current().Problems {
		fmt.Fprintf(serverLogOutput, "teamup: warning: %s\n", problem.String())
	}
	return config, nil
}

// onChange applies a reload or write to the running room. It never starts a
// model turn: it updates settings, records instruction revisions and appends
// one config.changed event.
func (c *roomConfig) onChange(change configprovider.Change, saved, running configprovider.State) {
	if c.repository == nil {
		return
	}
	report := func(err error) {
		if err != nil {
			_, _ = fmt.Fprintf(serverLogOutput, "teamup: warning: applying configuration %s: %v\n", change.Revision, err)
		}
	}
	previous := c.holder.Get()
	report(c.holder.Set(running.Room.Settings))
	if c.setConnectionTimeout != nil {
		report(c.setConnectionTimeout(time.Duration(running.Room.Settings.ConnectionTimeoutMS) * time.Millisecond))
	}
	c.repository.SetAllowDismissedRejoin(saved.Room.AllowDismissedRejoin)
	for _, section := range change.Sections {
		if section == "instructions" {
			report(c.repository.SyncInstructions(context.Background()))
		}
	}
	// An override file is a "members" section that no one but its member
	// hears of: the room-wide and service events leave it out, so an
	// override-only change has no room-wide event.
	sections := make([]string, 0, len(change.Sections))
	for _, section := range change.Sections {
		if section != "members" {
			sections = append(sections, section)
		}
	}
	room, err := settings.NewSnapshot(running.Room.Settings)
	report(err)
	var members []chat.MemberRevision
	for _, id := range change.Members {
		effective, err := running.EffectiveFor(room, id)
		if err != nil {
			report(err)
			continue
		}
		members = append(members, chat.MemberRevision{ID: id, Revision: effective.Revision, Sections: []string{"settings"}})
	}
	targetSections := sections
	if previous.LimitResume != running.Room.Settings.LimitResume || previous.LimitRetryIntervalMS != running.Room.Settings.LimitRetryIntervalMS {
		targetSections = append(append([]string(nil), sections...), "limit_resume")
	}
	report(c.repository.AppendConfigChanged(context.Background(), change.Revision, sections, c.targets(targetSections), members))
	if c.retryBlocked != nil && !change.PluginLoad {
		for _, err := range c.retryBlocked(context.Background()) {
			report(err)
		}
	}
}

// snapshotFor is the settings one member is told: the room values with that
// member's overrides, and the revision of exactly those values.
func (c *roomConfig) snapshotFor(memberID string) settings.Snapshot {
	room := c.snapshot()
	effective, err := c.provider.Current().EffectiveFor(room, memberID)
	if err != nil {
		_, _ = fmt.Fprintf(serverLogOutput, "teamup: warning: member %s is told the room values because its overrides do not apply: %v\n", memberID, err)
		return room
	}
	return effective
}

// attachMembers is the second phase of a start: with the database open, say
// what each override file's member is. It never refuses; what it did is
// logged.
func (c *roomConfig) attachMembers(store *storage.Store) {
	rows, err := store.DB().Query("SELECT member_id FROM members WHERE status='dismissed'")
	if err != nil {
		fmt.Fprintf(serverLogOutput, "Couldn't inspect dismissed connector logs: %v.\n", err)
	} else {
		var ids []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		for _, id := range ids {
			logrotate.RemoveMember(c.projectRoot, id, serverLogOutput)
		}
	}

	c.provider.SetMemberState(func(id string) (configprovider.MemberState, error) {
		var status string
		err := store.DB().QueryRow("SELECT status FROM members WHERE member_id = ?", id).Scan(&status)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return configprovider.MemberUnknown, nil
		case err != nil:
			return configprovider.MemberUnknown, err
		case status == "dismissed":
			return configprovider.MemberDismissed, nil
		default:
			return configprovider.MemberActive, nil
		}
	})
	for _, line := range c.provider.ApplyMemberState() {
		_, _ = fmt.Fprintf(serverLogOutput, "teamup: warning: %s\n", line)
	}
}

// pluginConfig is what one plugin is handed: the current revision and only the
// sections it uses. Every file applies live, so it reads the current state.
func (c *roomConfig) pluginConfig(pluginID string) plugins.PluginConfig {
	state := c.provider.Current()
	sections := plugins.Sections(pluginID, state.Templates, state.Plugins[pluginID])
	if pluginID == plugins.SessionManagerPluginID {
		policy := state.Room.Settings
		sections["limit_resume"], _ = json.Marshal(map[string]any{
			"limit_resume": policy.LimitResume, "limit_retry_interval_ms": policy.LimitRetryIntervalMS,
		})
	}
	return plugins.PluginConfig{Revision: state.Revision, Sections: sections}
}

func (c *roomConfig) snapshot() settings.Snapshot {
	snapshot, _ := settings.NewSnapshotAt(c.provider.Current().Revision, c.holder.Get())
	return snapshot
}

// Document implements httpapi.ConfigService.
func (c *roomConfig) Document(_ context.Context, memberID string) httpapi.ConfigDocument {
	state := c.provider.Current()
	document := httpapi.ConfigDocument{Problems: problemLines(state.Problems), Revision: state.Revision, Entries: []httpapi.ConfigEntry{}, Plugins: map[string]json.RawMessage{}}
	for _, entry := range c.provider.Entries() {
		document.Entries = append(document.Entries, httpapi.ConfigEntry{Key: entry.Key, Saved: entry.Saved, Running: entry.Running,
			Default: entry.Default, StartOnly: entry.StartOnly, Pending: entry.Pending, Meaning: entry.Meaning,
			Label: entry.Label, Group: entry.Group, Unit: entry.Unit, Minimum: entry.Minimum, Maximum: entry.Maximum, NeverValue: entry.Never, ShownWith: httpapi.ShownWith(entry.ShownWith)})
	}
	if len(state.Templates) > 0 {
		document.Templates = json.RawMessage(state.Templates)
	}
	ids := make([]string, 0, len(state.Plugins))
	for id := range state.Plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		document.Plugins[id] = json.RawMessage(state.Plugins[id])
	}
	if memberID != "" {
		// An agent reads what it is told: its effective values and revision.
		document.Revision = c.snapshotFor(memberID).Revision
		overrides := state.Members[memberID]
		for i, entry := range document.Entries {
			if value, ok := overrides[entry.Key]; ok {
				document.Entries[i].Saved, document.Entries[i].Running = value, value
			}
		}
		return document
	}
	display, err := plugininstall.PluginSettingsDisplay(c.projectRoot, document.Plugins)
	if err != nil {
		document.Problems = append(document.Problems, "Couldn't read plugin settings: "+err.Error())
		display = map[string]configprovider.PluginSettingsSection{}
	}
	document.PluginSettings = &display
	edited := c.provider.FilesEdited()
	document.FilesEdited = &edited
	if len(state.Members) > 0 {
		document.Members = map[string]map[string]int64{}
		for id, overrides := range state.Members {
			document.Members[id] = overrides
		}
	}
	return document
}

func (c *roomConfig) Reload(context.Context) configprovider.Result { return c.provider.Reload() }

func (c *roomConfig) Write(_ context.Context, section, expectedRevision string, values map[string]json.RawMessage) (configprovider.Change, []configprovider.Problem, error) {
	return c.provider.WriteSection(section, expectedRevision, values)
}

// memberDismissed removes a dismissed or departed member's override file. It
// is the chat repository's OnMemberDismissed hook.
func (c *roomConfig) memberDismissed(memberID string) {
	logrotate.RemoveMember(c.projectRoot, memberID, serverLogOutput)
	if err := c.provider.DeleteMemberOverrides(memberID); err != nil {
		_, _ = fmt.Fprintf(serverLogOutput, "teamup: warning: removing the overrides of member %s: %v\n", memberID, err)
	}
}

func problemLines(ps []configprovider.Problem) []string {
	out := []string{}
	for _, p := range ps {
		out = append(out, p.String())
	}
	return out
}

// loadPlugin prepares only the selected bundle's settings for its launch.
func (c *roomConfig) loadPlugin(id string) error {
	result := c.provider.LoadPlugin(id, false)
	for _, line := range result.Change.Lines {
		fmt.Fprintf(serverLogOutput, "teamup: %s\n", line)
	}
	if !result.Applied && len(result.Problems) > 0 {
		return ConfigProblems(result.Problems)
	}
	return nil
}

func (c *roomConfig) loadInstalledPlugin(id string) {
	result := c.provider.LoadPlugin(id, true)
	for _, line := range result.Change.Lines {
		fmt.Fprintf(serverLogOutput, "teamup: %s\n", line)
	}
	if !result.Applied {
		for _, problem := range result.Problems {
			fmt.Fprintf(serverLogOutput, "teamup: warning: %s\n", problem.String())
		}
	}
}
