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
		snapshot.roomErr = tuiRead(executable, dir, &snapshot.room, "status", "--json")
		readTUIAgents(executable, dir, &snapshot)
		if snapshot.agentsErr != nil && tuiRoomStopped(dir) {
			snapshot.agentsErr = nil
			snapshot.room.State = "not_running"
		}
		readTUIPlugins(executable, dir, &snapshot)
	})
	work.Go(func() {
		snapshot.webErr = tuiRead(executable, dir, &snapshot.web, "web", "status", "--json")
	})
	work.Go(func() {
		var document struct{ Configuration httpapi.ConfigDocument }
		snapshot.configErr = tuiRead(executable, dir, &document, "config", "show", "--json")
		if snapshot.configErr == nil {
			if document.Configuration.Revision == "" {
				snapshot.configErr = errors.New("The response did not include a configuration revision.")
			} else {
				snapshot.config = document.Configuration
			}
		}
	})
	work.Go(func() { readTUIVersion(executable, dir, &snapshot) })
	work.Wait()
	return snapshot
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
