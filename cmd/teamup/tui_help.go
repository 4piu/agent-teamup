package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/toolchain"
	tea "github.com/charmbracelet/bubbletea"
)

type tuiVersion struct {
	Manager buildinfo.Info
	channel string
}

func readTUIVersion(executable, dir string, snapshot *tuiSnapshot) {
	snapshot.versionErr = tuiRead(executable, dir, &snapshot.version, "version", "--json")
	if snapshot.versionErr != nil {
		return
	}
	doc, err := toolchain.Read(dir)
	if err != nil {
		snapshot.versionErr = err
		return
	}
	snapshot.version.channel = doc.ReleaseChannel()
}

func (m *tuiModel) helpRows() []tuiRow {
	if m.data.versionErr != nil {
		return tuiReadFailure("version", m.data.versionErr)
	}
	report := tuiRow{id: "report", name: "Save a diagnostics report", action: true, meaning: "Save a report to attach when you report a problem.", enter: m.saveDiagnostics}
	rows := []tuiRow{report}
	for _, update := range m.data.room.Updates {
		if update.Part != "teamup" && update.Part != "core" {
			continue
		}
		rows = append(rows, tuiRow{id: "update", name: "Update Teamup", value: update.Installed + " → " + update.Newest, action: true, meaning: "Install the latest Teamup release.", enter: func() tea.Cmd {
			return m.confirm("Update Teamup now? The room restarts.", func() tea.Cmd {
				return m.invoke("Update Teamup", "Teamup updated.", "update")
			})
		}})
		break
	}
	version, channel := m.data.version.Manager.Version, m.data.version.channel
	versionLabel := version
	if channel != "" {
		versionLabel += " (" + channel + ")"
	}
	return append(rows,
		tuiRow{id: "version", name: "Version", value: versionLabel, meaning: "The installed Teamup version and its release channel."},
		tuiRow{id: "channel", name: "Release channel", value: channel, meaning: "Choose which Teamup releases to install.", enter: func() tea.Cmd {
			return m.pick("Release channel", channel, []tuiChoice{{label: "stable", value: "stable"}, {label: "dev", value: "dev"}}, func(choice string) tea.Cmd {
				return m.confirm("Switch to "+choice+" and update now?", func() tea.Cmd {
					return m.invoke("Switch to "+choice, "Now on "+choice+".", "update", "--channel", choice)
				})
			})
		}},
		tuiRow{id: "remove-project", name: "Remove Teamup from this folder", action: true, colour: "31", meaning: "Remove Teamup and this room's data from the folder.", enter: func() tea.Cmd {
			return m.confirm("Remove Teamup from this folder? Its room, messages and settings are deleted. Your apps' own conversations stay.", func() tea.Cmd {
				return m.start(tuiCommand{verb: "Remove Teamup from this folder", args: []string{"delete", "--yes"}, finish: func() { m.destroyed = true }})
			})
		}},
	)
}

func (m *tuiModel) saveDiagnostics() tea.Cmd {
	name := "teamup-report-" + time.Now().Format("20060102-150405") + ".txt"
	dir, executable := m.cwd, m.executable
	return m.start(tuiCommand{verb: "Save a diagnostics report", result: fmt.Sprintf("Saved a diagnostics report to %s. Attach it when you report a problem.", name),
		args: []string{"check"}, run: func(ctx context.Context) (string, string, error) {
			out, diagnostic, err := tuiRun(ctx, executable, dir, []string{"check"})
			if err == nil {
				err = saveTUIReport(filepath.Join(dir, name), out+diagnostic)
			}
			return out, diagnostic, err
		}})
}

func saveTUIReport(path, text string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("could not create the report file: %w", err)
	}
	_, writeErr := file.WriteString(text)
	closeErr := file.Close()
	if writeErr != nil {
		_ = os.Remove(path)
		return writeErr
	}
	if closeErr != nil {
		_ = os.Remove(path)
	}
	return closeErr
}
