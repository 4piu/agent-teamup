package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	if m.firstReads&tuiReadVersion != 0 {
		report = tuiPendingRow(report.id, report.name)
	}
	rows := []tuiRow{report}
	for _, update := range m.data.room.Updates {
		if update.Part != "teamup" && update.Part != "core" {
			continue
		}
		rows = append(rows, tuiRow{id: "update", name: "Update Teamup", value: update.Installed + " → " + update.Newest, action: true, meaning: "Install the latest Teamup release.", enter: func() tea.Cmd {
			return m.confirm("Update Teamup now? The room stops while it updates, then starts again.", func() tea.Cmd {
				return m.updateTeamup("Update Teamup", "Teamup updated.")
			})
		}})
		break
	}
	if m.firstReads&tuiReadVersion != 0 {
		return append(rows,
			tuiPendingRow("version", "Version"),
			tuiPendingRow("channel", "Release channel"),
			tuiPendingRow("remove-project", "Remove Teamup from this folder"),
		)
	}
	version, channel := m.data.version.Manager.Version, m.data.version.channel
	versionLabel := version
	if channel != "" {
		versionLabel += " (" + channel + ")"
	}
	var changeChannel func() tea.Cmd
	if m.firstReads&tuiReadRoom == 0 {
		changeChannel = func() tea.Cmd {
			return m.pick("Release channel", channel, []tuiChoice{{label: "stable", value: "stable"}, {label: "dev", value: "dev"}}, func(choice string) tea.Cmd {
				return m.confirm("Switch to "+choice+" and update now? The room stops while it updates, then starts again.", func() tea.Cmd {
					return m.updateTeamup("Switch to "+choice, "Now on "+choice+".", "--channel", choice)
				})
			})
		}
	}
	return append(rows,
		tuiRow{id: "version", name: "Version", value: versionLabel, meaning: "The installed Teamup version and its release channel."},
		tuiRow{id: "channel", name: "Release channel", value: channel, meaning: "Choose which Teamup releases to install.", enter: changeChannel},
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
		args: []string{"check"}, run: func(ctx context.Context) tuiCommandResult {
			result := tuiRun(ctx, executable, dir, []string{"check"})
			if result.err == nil {
				result.err = saveTUIReport(filepath.Join(dir, name), result.details())
			}
			return result
		}})
}

func saveTUIReport(path, text string) error {
	file, err := createTUIReport(path)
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

func (m *tuiModel) updateTeamup(verb, success string, options ...string) tea.Cmd {
	executable, dir := m.executable, m.cwd
	args := append([]string{"update"}, options...)
	running := m.roomState() == "running"
	return m.start(tuiCommand{
		verb: verb, result: success + " Quit and reopen the menu to use the new version.", args: args,
		run: func(ctx context.Context) tuiCommandResult {
			return runTUIUpdate(ctx, running, func(ctx context.Context, args []string) tuiCommandResult {
				return tuiRun(ctx, executable, dir, args)
			}, args)
		},
	})
}

func runTUIUpdate(ctx context.Context, running bool, child func(context.Context, []string) tuiCommandResult, args []string) tuiCommandResult {
	if !running {
		return child(ctx, args)
	}
	if ctx.Err() != nil {
		return tuiCommandResult{err: ctx.Err()}
	}
	var output strings.Builder
	var first tuiCommandResult
	run := func(ctx context.Context, args []string) {
		result := child(ctx, args)
		if result.err != nil && first.err == nil {
			first.err = result.err
			first.reason = tuiReason(result.stderr, result.err)
		}
		if detail := result.details(); detail != "" {
			if output.Len() > 0 {
				output.WriteByte('\n')
			}
			output.WriteString(strings.TrimSuffix(detail, "\n"))
		}
	}
	run(ctx, []string{"stop"})
	if first.err == nil {
		if first.err = ctx.Err(); first.err == nil {
			run(ctx, args)
		}
	}
	// Restore a room that was running even when the update failed or was
	// cancelled. Recovery has its own bound so quitting cannot leave it waiting.
	restart, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	run(restart, []string{"start"})
	first.output = output.String()
	return first
}
