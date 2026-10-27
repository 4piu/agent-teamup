//go:build linux

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/settings"
)

// roomConfig connects the configuration provider to the running room: the
// live settings holder, the instruction revisions and the config.changed
// event all follow a reload or write.
type roomConfig struct {
	provider *configprovider.Provider
	holder   *settings.Holder
	// repository is set once the chat repository exists; changes that arrive
	// before then cannot happen, because the provider is only reachable
	// through the routes after start.
	repository *chat.Repository
	// serviceTargets names the services whose own sections these sections
	// touch; nil until the plugin repository exists.
	serviceTargets       func(ctx context.Context, sections []string) []string
	setConnectionTimeout func(time.Duration) error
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
	config := &roomConfig{}
	provider, problems := configprovider.Open(folder, configprovider.Options{OnChange: config.onChange})
	if len(problems) > 0 {
		return nil, ConfigProblems(problems)
	}
	holder, err := settings.NewHolder(provider.Running().Room.Settings)
	if err != nil {
		return nil, err
	}
	config.provider, config.holder = provider, holder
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
			_, _ = fmt.Fprintf(os.Stderr, "teamup: warning: applying configuration %s: %v\n", change.Revision, err)
		}
	}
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
	report(c.repository.AppendConfigChanged(context.Background(), change.Revision, change.Sections, c.targets(change.Sections)))
}

func (c *roomConfig) agentsAfterServerRestart() (plugins.AgentsAfterServerRestart, error) {
	return plugins.ParseAgentsAfterServerRestart(c.provider.Current().Room.AgentsAfterServerRestart)
}

// pluginConfig is what one plugin is handed: the current revision and only the
// sections it uses. Every file applies live, so it reads the current state.
func (c *roomConfig) pluginConfig(pluginID string) plugins.PluginConfig {
	state := c.provider.Current()
	return plugins.PluginConfig{Revision: state.Revision, Sections: plugins.Sections(pluginID, state.Templates, state.Plugins[pluginID])}
}

func (c *roomConfig) snapshot() settings.Snapshot {
	snapshot, _ := settings.NewSnapshotAt(c.provider.Current().Revision, c.holder.Get())
	return snapshot
}

// Document implements httpapi.ConfigService.
func (c *roomConfig) Document(context.Context) httpapi.ConfigDocument {
	state := c.provider.Current()
	document := httpapi.ConfigDocument{Revision: state.Revision, Entries: []httpapi.ConfigEntry{}, Plugins: map[string]json.RawMessage{}}
	for _, entry := range c.provider.Entries() {
		document.Entries = append(document.Entries, httpapi.ConfigEntry{Key: entry.Key, Saved: entry.Saved, Running: entry.Running,
			Default: entry.Default, StartOnly: entry.StartOnly, Pending: entry.Pending, Meaning: entry.Meaning})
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
	return document
}

func (c *roomConfig) Reload(context.Context) configprovider.Result { return c.provider.Reload() }

func (c *roomConfig) Write(_ context.Context, section, expectedRevision string, values map[string]json.RawMessage) (configprovider.Change, []configprovider.Problem, error) {
	return c.provider.WriteSection(section, expectedRevision, values)
}
