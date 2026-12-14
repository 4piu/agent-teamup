package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	tea "github.com/charmbracelet/bubbletea"
)

type tuiRoomStatus struct {
	State   string
	Updates []updateNotice
	Release *releaseDifference
}

type tuiWebStatus struct {
	State, Address, Listen string
	Addresses              []string
	Pairing                *webserver.Pairing
}

type tuiSnapshot struct {
	version                               tuiVersion
	versionErr                            error
	plugins                               []plugins.PluginStatus
	pluginsErr, pluginStatusErr           error
	room                                  tuiRoomStatus
	web                                   tuiWebStatus
	config                                httpapi.ConfigDocument
	pluginSettings                        map[string]configprovider.PluginSettingsSection
	roomErr, webErr, configErr, agentsErr error
	agents                                []tuiAgent
	hosts                                 []tuiHost
	hostsErr, agentHistoryErr             error
	afterSettingsSave                     bool
	helpCheckSequence                     uint64
}

type tuiReadSection uint8

const (
	tuiReadRoom tuiReadSection = 1 << iota
	tuiReadWeb
	tuiReadConfig
	tuiReadAgents
	tuiReadPlugins
	tuiReadVersion
	tuiReadHosts
	tuiReadPluginStatus
)

type tuiFirstRead struct {
	section  tuiReadSection
	snapshot tuiSnapshot
}

func (m *tuiModel) firstRead(section tuiReadSection, snapshot tuiSnapshot, read func(string, string, *tuiSnapshot)) tea.Cmd {
	executable, dir := m.executable, m.cwd
	return func() tea.Msg {
		read(executable, dir, &snapshot)
		return tuiFirstRead{section: section, snapshot: snapshot}
	}
}

func (m *tuiModel) applyFirstRead(read tuiFirstRead) tea.Cmd {
	m.firstReads &^= read.section
	next := read.snapshot
	var commands []tea.Cmd
	switch read.section {
	case tuiReadRoom:
		m.data.room, m.data.roomErr = next.room, next.roomErr
		if next.roomErr == nil && next.room.State == "running" {
			commands = append(commands,
				m.firstRead(tuiReadAgents, next, readTUIAgentList),
				m.firstRead(tuiReadHosts, next, readTUIAgentHosts),
			)
		} else {
			m.firstReads &^= tuiReadAgents | tuiReadHosts
		}
		commands = append(commands, m.firstPluginStatus())
	case tuiReadWeb:
		m.data.web, m.data.webErr = next.web, next.webErr
	case tuiReadConfig:
		m.data.config, m.data.configErr = next.config, next.configErr
		m.data.pluginSettings = next.pluginSettings
	case tuiReadVersion:
		m.data.version, m.data.versionErr = next.version, next.versionErr
	case tuiReadAgents:
		m.data.agents, m.data.agentsErr = next.agents, next.agentsErr
		m.noteFirstReadRoomStop(next.room)
		if m.roomState() != "running" {
			break
		}
		for i := range m.data.agents {
			agent := &m.data.agents[i]
			if agent.ControlMode == "managed" && agent.Worker == nil {
				agent.historyPending = true
				m.firstHistories++
				executable, dir, id := m.executable, m.cwd, agent.ID
				commands = append(commands, func() tea.Msg {
					creating, err := readTUIAgentHistory(executable, dir, id)
					return tuiFirstHistory{id: id, creating: creating, err: err, roomStopped: err != nil && tuiRoomStopped(dir)}
				})
			}
		}
	case tuiReadHosts:
		m.data.hosts, m.data.hostsErr = next.hosts, next.hostsErr
		m.noteFirstReadRoomStop(next.room)
	case tuiReadPlugins:
		m.data.plugins, m.data.pluginsErr = next.plugins, next.pluginsErr
		commands = append(commands, m.firstPluginStatus())
	case tuiReadPluginStatus:
		m.data.plugins, m.data.pluginStatusErr = next.plugins, next.pluginStatusErr
		m.noteFirstReadRoomStop(next.room)
	}
	return tea.Batch(append(commands, m.finishFirstReads())...)
}

// The local list is independent of room status. Only the status query needs
// both the registrations and confirmation that the room is running.
func (m *tuiModel) firstPluginStatus() tea.Cmd {
	if m.firstReads&(tuiReadRoom|tuiReadPlugins) != 0 {
		return nil
	}
	if m.data.room.State != "running" || len(m.data.plugins) == 0 {
		m.firstReads &^= tuiReadPluginStatus
		return nil
	}
	return m.firstRead(tuiReadPluginStatus, tuiSnapshot{
		room: m.data.room, plugins: slices.Clone(m.data.plugins),
	}, readTUIPluginStatus)
}

type tuiFirstHistory struct {
	id                    string
	creating, roomStopped bool
	err                   error
}

func (m *tuiModel) applyFirstHistory(read tuiFirstHistory) tea.Cmd {
	if read.roomStopped {
		m.data.room.State = "not_running"
		read.err = nil
	}
	for i := range m.data.agents {
		agent := &m.data.agents[i]
		if agent.ID == read.id && agent.historyPending {
			agent.creating, agent.historyPending = read.creating, false
			if m.data.agentHistoryErr == nil {
				m.data.agentHistoryErr = read.err
			}
			m.firstHistories--
			break
		}
	}
	return m.finishFirstReads()
}

func (m *tuiModel) finishFirstReads() tea.Cmd {
	if m.firstReads != 0 || m.firstHistories != 0 {
		return nil
	}
	m.refreshing = false
	if m.refreshAgain {
		m.refreshAgain = false
		return m.requestRefresh()
	}
	return nil
}

func (m *tuiModel) noteFirstReadRoomStop(room tuiRoomStatus) {
	if room.State == "not_running" {
		m.data.room.State = room.State
	}
}

func tuiRead(executable, dir string, target any, argv ...string) error {
	data, err := queryJSON(executable, dir, argv...)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil || !atEnd(decoder) {
		return errors.New("The response was not valid JSON.")
	}
	return nil
}

func (m *tuiModel) requestRefresh() tea.Cmd {
	if m.refreshing {
		m.refreshAgain = true
		return nil
	}
	m.refreshing = true
	executable, dir := m.executable, m.cwd
	// A snapshot already being read may have captured the revision before
	// the save. Only a refresh started afterwards can acknowledge it.
	afterSave, helpCheckSequence := m.awaitingSettingsRefresh, m.helpCheckSequence
	return func() tea.Msg {
		snapshot := readTUISnapshot(executable, dir)
		snapshot.afterSettingsSave = afterSave
		snapshot.helpCheckSequence = helpCheckSequence
		return snapshot
	}
}

func readTUISnapshot(executable, dir string) tuiSnapshot {
	var snapshot tuiSnapshot
	var work sync.WaitGroup
	work.Go(func() {
		readTUIRoom(executable, dir, &snapshot)
		readTUIAgentsAndCheckRoom(executable, dir, &snapshot)
		readTUIPlugins(executable, dir, &snapshot)
	})
	work.Go(func() { readTUIWeb(executable, dir, &snapshot) })
	work.Go(func() { readTUIConfig(executable, dir, &snapshot) })
	work.Go(func() { readTUIVersion(executable, dir, &snapshot) })
	work.Wait()
	return snapshot
}

func readTUIRoom(executable, dir string, snapshot *tuiSnapshot) {
	snapshot.roomErr = tuiRead(executable, dir, &snapshot.room, "status", "--json")
}

func readTUIWeb(executable, dir string, snapshot *tuiSnapshot) {
	snapshot.webErr = tuiRead(executable, dir, &snapshot.web, "web", "status", "--json")
}

func readTUIConfig(executable, dir string, snapshot *tuiSnapshot) {
	var document struct {
		Configuration struct {
			httpapi.ConfigDocument
			Plugins map[string]configprovider.PluginSettingsSection `json:"plugins"`
		}
	}
	snapshot.configErr = tuiRead(executable, dir, &document, "config", "show", "--json")
	if snapshot.configErr != nil {
		return
	}
	if document.Configuration.Revision == "" {
		snapshot.configErr = errors.New("The response did not include a configuration revision.")
		return
	}
	snapshot.config = document.Configuration.ConfigDocument
	snapshot.pluginSettings = document.Configuration.Plugins
}

func readTUIAgentsAndCheckRoom(executable, dir string, snapshot *tuiSnapshot) {
	readTUIAgents(executable, dir, snapshot)
	if snapshot.agentsErr != nil && tuiRoomStopped(dir) {
		snapshot.agentsErr = nil
		snapshot.room.State = "not_running"
	}
}

// A passive read can race with an idle stop after the status query.
func tuiRoomStopped(dir string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, state, _ := runtimecore.InspectPassive(ctx, dir)
	return state == runtimecore.PassiveServerAbsent
}

func tuiReadFailure(what string, err error) []tuiRow {
	return []tuiRow{{id: "error", value: "Couldn't read " + what + ": " + tuiReason(err.Error(), err)}}
}
