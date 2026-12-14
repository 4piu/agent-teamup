package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	tea "github.com/charmbracelet/bubbletea"
)

type tuiVersion struct {
	Manager struct {
		buildinfo.Info
		Channel string `json:"channel"`
	}
}

func readTUIVersion(executable, dir string, snapshot *tuiSnapshot) {
	snapshot.versionErr = tuiRead(executable, dir, &snapshot.version, "version", "--json")
}

type tuiUpdateCheck struct {
	value, newest string
}

func (m *tuiModel) applyHelpStatus(snapshot *tuiSnapshot) {
	if snapshot.helpCheckSequence != m.helpCheckSequence {
		// A read already in flight may have seen the cache before the check.
		snapshot.room.Updates, snapshot.room.Release = m.data.room.Updates, m.data.room.Release
		return
	}
	version := snapshot.version.Manager.Version
	if tuiNewestRelease(snapshot.room.Updates, version) != "" ||
		snapshot.room.Release != nil && snapshot.room.Release.Installed != version {
		m.helpCheck = tuiUpdateCheck{}
	}
}

func tuiNewestRelease(updates []updateNotice, version string) string {
	for _, update := range updates {
		if update.Part == "teamup" && update.Newest != "" && packageacquire.CompareVersions(update.Newest, version) > 0 {
			return update.Newest
		}
	}
	return ""
}

func (m *tuiModel) helpRows() []tuiRow {
	report := tuiRow{id: "report", name: "Save a diagnostics report", action: true, meaning: "Save a report to attach when you report a problem.", enter: m.saveDiagnostics}
	if m.firstReads&tuiReadVersion != 0 {
		report = tuiPendingRow(report.id, report.name)
		return []tuiRow{report, tuiPendingRow("update", "Check for updates"), tuiPendingRow("version", "Version"),
			tuiPendingRow("channel", "Release channel"), tuiPendingRow("remove-project", "Remove Teamup from this folder")}
	}
	version, channel := m.data.version.Manager.Version, m.data.version.Manager.Channel
	roomVersion := version
	if release := m.data.room.Release; release != nil {
		roomVersion = release.Installed
	}
	update := tuiPendingRow("update", "Check for updates")
	versionLabel := version + " (" + channel + ") · this room runs " + roomVersion
	if m.firstReads&tuiReadRoom == 0 {
		update = m.helpUpdateRow(version, roomVersion)
	} else {
		versionLabel = "…"
	}
	channelRow := tuiRow{id: "channel", name: "Release channel", value: channel,
		meaning: "Choose which Teamup releases this computer installs. Switching updates this project."}
	switch m.roomState() {
	case "running", "stopped", "not_running":
		channelRow.enter = func() tea.Cmd {
			return m.pick("Release channel", channel, []tuiChoice{{label: "stable", value: "stable"}, {label: "dev", value: "dev"}}, func(choice string) tea.Cmd {
				if choice == channel {
					m.result, m.details = "Already on "+channel+". Use Check for updates to look for a newer release.", ""
					return nil
				}
				question := "Switch to " + choice + " and update " + filepath.Base(m.cwd) + "?"
				return m.confirmHelpUpdate(question, " Its room uses the new version when it next starts.",
					"Switch to "+choice, func(bool) string {
						return "Now on " + choice + ". Quit and reopen the menu to use the new version."
					}, "--channel", choice)
			})
		}
	}
	return []tuiRow{report, update,
		{id: "version", name: "Version", value: versionLabel, meaning: "The installed Teamup version and the version this room runs."},
		channelRow,
		{id: "remove-project", name: "Remove Teamup from this folder", action: true, colour: "31", meaning: "Remove Teamup and this room's data from the folder.", enter: func() tea.Cmd {
			return m.confirm("Remove Teamup from this folder? Its room, messages and settings are deleted. Your apps' own conversations stay.", func() tea.Cmd {
				return m.start(tuiCommand{verb: "Remove Teamup from this folder", args: []string{"delete", "--yes"}, finish: func() { m.destroyed = true }})
			})
		}},
	}
}

func (m *tuiModel) helpUpdateRow(version, roomVersion string) tuiRow {
	newest := tuiNewestRelease(m.data.room.Updates, version)
	if newest == "" && m.helpCheck.newest != "" && packageacquire.CompareVersions(m.helpCheck.newest, version) > 0 {
		newest = m.helpCheck.newest
	}
	row := tuiRow{id: "update", name: "Check for updates", value: m.helpCheck.value, action: true,
		meaning: "Check for a newer Teamup release.", enter: m.checkForUpdates}
	target := version
	switch {
	case newest != "":
		target, row.value = newest, newest+" available"
	case roomVersion != version:
		row.value = "this room runs " + roomVersion
	default:
		return row
	}
	row.name = "Update to " + target
	row.meaning = "Install this Teamup release in the project."
	row.enter = nil
	switch m.roomState() {
	case "running", "stopped", "not_running":
		row.enter = func() tea.Cmd {
			question := "Update " + filepath.Base(m.cwd) + " to " + target + "?"
			return m.confirmHelpUpdate(question, " Its room uses it when it next starts.", row.name, func(running bool) string {
				if running {
					return "Updated to " + target + ". Quit and reopen the menu to use the new version."
				}
				return "Updated to " + target + ". The room uses it when it next starts."
			})
		}
	}
	return row
}

func inspectHelpRoomRunning(ctx context.Context, dir string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, state, err := runtimecore.InspectPassive(ctx, dir)
	return state == runtimecore.PassiveServerRunning, err
}

func (m *tuiModel) confirmHelpUpdate(question, whenStopped, verb string, success func(bool) string, options ...string) tea.Cmd {
	running, err := m.inspectHelpRoom(context.Background(), m.cwd)
	if err != nil {
		m.result = "Couldn't read room status: " + tuiReason("", err)
		m.details = err.Error()
		return nil
	}
	ending := whenStopped
	if running {
		ending = " Its room stops while it updates, then starts again."
	}
	return m.confirm(question+ending, func() tea.Cmd {
		return m.updateTeamup(running, verb, success, options...)
	})
}

func (m *tuiModel) checkForUpdates() tea.Cmd {
	executable, dir := m.executable, m.cwd
	args := []string{"update", "--check"}
	return m.start(tuiCommand{verb: "Check for updates", progress: "Checking for updates", args: args, run: func(ctx context.Context) tuiCommandResult {
		result := tuiRun(ctx, executable, dir, args)
		if result.err != nil {
			reason := tuiReason(result.stderr, result.err)
			if strings.HasPrefix(reason, "couldn't check the ") {
				if _, detail, ok := strings.Cut(reason, ": "); ok {
					reason = detail
				}
			}
			result.reason = reason
			return result
		}
		line := strings.TrimPrefix(strings.TrimSpace(result.output), "teamup: ")
		answer := tuiUpdateCheck{}
		if newest, ok := strings.CutSuffix(line, " available"); ok {
			if _, target, ok := strings.Cut(newest, " → "); ok && target != "" {
				answer.newest = target
				result.notice = "Teamup " + target + " is available."
			}
		} else {
			switch {
			case strings.HasPrefix(line, "up to date ("):
				answer.value = "Up" + strings.TrimPrefix(line, "up")
				result.notice = "Teamup is up to date."
			case strings.HasPrefix(line, "no ") && strings.HasSuffix(line, " release for this computer"):
				answer.value = "No release for this computer"
				result.notice = "No" + strings.TrimPrefix(line, "no") + "."
			case strings.HasPrefix(line, "built from source ("):
				answer.value = "Built from source"
				result.notice = "This Teamup is built from source, so it isn't checked for releases."
			}
		}
		if result.notice == "" {
			result.err = errors.New("Teamup didn't return an update check result.")
		} else {
			result.updateCheck = &answer
		}
		return result
	}})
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

func (m *tuiModel) updateTeamup(restartConfirmed bool, verb string, success func(bool) string, options ...string) tea.Cmd {
	executable, dir, inspectRoom := m.executable, m.cwd, m.inspectHelpRoom
	args := append([]string{"update"}, options...)
	return m.start(tuiCommand{
		verb: verb, args: args,
		run: func(ctx context.Context) tuiCommandResult {
			result, running := runTUIUpdate(ctx, restartConfirmed, func(ctx context.Context) (bool, error) {
				return inspectRoom(ctx, dir)
			}, func(ctx context.Context, args []string) tuiCommandResult {
				return tuiRun(ctx, executable, dir, args)
			}, args)
			if result.err == nil {
				result.notice = success(running) + result.notice
			}
			return result
		},
	})
}

func runTUIUpdate(ctx context.Context, restartConfirmed bool, inspectRoom func(context.Context) (bool, error), child func(context.Context, []string) tuiCommandResult, args []string) (tuiCommandResult, bool) {
	if ctx.Err() != nil {
		return tuiCommandResult{err: ctx.Err()}, false
	}
	var web tuiWebStatus
	probe := child(ctx, []string{"web", "status", "--json"})
	webRunning := probe.err == nil && json.Unmarshal([]byte(probe.output), &web) == nil && web.State == "running"
	if ctx.Err() != nil {
		return tuiCommandResult{err: ctx.Err()}, false
	}
	running, err := inspectRoom(ctx)
	if err != nil {
		return tuiCommandResult{err: fmt.Errorf("couldn't read room status: %w", err)}, false
	}
	if running && !restartConfirmed {
		return tuiCommandResult{err: errors.New("the room started after you opened the confirmation. Choose the update again to confirm a restart.")}, false
	}
	if !running {
		result := child(ctx, args)
		if result.err == nil && webRunning {
			result.notice = " Restart the web page server to load the new page."
		}
		return result, false
	}
	var output strings.Builder
	var first tuiCommandResult
	run := func(ctx context.Context, args []string) bool {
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
		return result.err == nil
	}
	webStopped := webRunning && run(ctx, []string{"web", "stop"})
	roomStopped := ctx.Err() == nil && run(ctx, []string{"stop"})
	if roomStopped && ctx.Err() == nil {
		run(ctx, args)
	}
	if first.err == nil {
		first.err = ctx.Err()
	}
	// Restore the services even when the update failed or was cancelled.
	restart, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	roomStarted := run(restart, []string{"start"})
	if webStopped && roomStarted {
		webStarted := run(restart, []string{"web", "start", "--listen", web.Listen})
		if webStarted && first.err == nil {
			first.notice = " Reload the web page to use it."
		}
	}
	first.output = output.String()
	return first, true
}
