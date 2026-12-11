package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/httpapi"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	tea "github.com/charmbracelet/bubbletea"
)

type tuiRoomStatus struct {
	State   string
	Updates []updateNotice
}

type tuiWebStatus struct {
	State, Address string
	Pairing        *webserver.Pairing
}

type tuiSnapshot struct {
	version                               tuiVersion
	versionErr                            error
	plugins                               []plugins.PluginStatus
	pluginsErr                            error
	room                                  tuiRoomStatus
	web                                   tuiWebStatus
	config                                httpapi.ConfigDocument
	roomErr, webErr, configErr, agentsErr error
	agents                                []tuiAgent
	hosts                                 []tuiHost
	afterSettingsSave                     bool
}

type tuiReadSection uint8

const (
	tuiReadRoom tuiReadSection = 1 << iota
	tuiReadWeb
	tuiReadConfig
	tuiReadAgents
	tuiReadPlugins
	tuiReadVersion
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
	switch read.section {
	case tuiReadRoom:
		m.data.room, m.data.roomErr = next.room, next.roomErr
		// Agent and plugin reads use the returned room state to decide
		// whether to query the running room.
		return tea.Batch(
			m.firstRead(tuiReadAgents, next, readTUIAgentsAndCheckRoom),
			m.firstRead(tuiReadPlugins, next, readTUIPlugins),
		)
	case tuiReadWeb:
		m.data.web, m.data.webErr = next.web, next.webErr
	case tuiReadConfig:
		m.data.config, m.data.configErr = next.config, next.configErr
	case tuiReadVersion:
		m.data.version, m.data.versionErr = next.version, next.versionErr
	case tuiReadAgents:
		m.data.agents, m.data.hosts, m.data.agentsErr = next.agents, next.hosts, next.agentsErr
		m.noteFirstReadRoomStop(next.room)
	case tuiReadPlugins:
		m.data.plugins, m.data.pluginsErr = next.plugins, next.pluginsErr
		m.noteFirstReadRoomStop(next.room)
	}
	if m.firstReads == 0 {
		m.refreshing = false
		if m.refreshAgain {
			m.refreshAgain = false
			return m.requestRefresh()
		}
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
	afterSave := m.awaitingSettingsRefresh
	return func() tea.Msg {
		snapshot := readTUISnapshot(executable, dir)
		snapshot.afterSettingsSave = afterSave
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
	var document struct{ Configuration httpapi.ConfigDocument }
	snapshot.configErr = tuiRead(executable, dir, &document, "config", "show", "--json")
	if snapshot.configErr != nil {
		return
	}
	if document.Configuration.Revision == "" {
		snapshot.configErr = errors.New("The response did not include a configuration revision.")
		return
	}
	snapshot.config = document.Configuration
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
