package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"

	"github.com/4piu/agent-teamup/internal/project"
)

// Status reuses an answer for 24 hours. A fresh check takes at most 5 seconds.
const (
	updateCheckTTL     = 24 * time.Hour
	updateCheckTimeout = 5 * time.Second
)

type updateNotice struct {
	Part      string `json:"part"`
	Installed string `json:"installed"`
	Newest    string `json:"newest"`
}

type releaseDifference struct {
	Installed string `json:"installed"`
	Teamup    string `json:"teamup"`
}

type updateCheckFile struct {
	CheckedAt time.Time         `json:"checked_at"`
	Channel   string            `json:"channel"`
	Newest    map[string]string `json:"newest"`
}

func updateCheckPath(root string) string {
	return filepath.Join(root, ".teamup", "run", "update-check.json")
}

// clearUpdateCheck makes the next `teamup status` read the release source
// again.
func clearUpdateCheck(root string) { _ = os.Remove(updateCheckPath(root)) }

// Seams for tests: the core that answers `status` and the update check.
var (
	statusCore    = prepareCore
	statusUpdates = checkForUpdates
)

// childExit is the exit status of a core that `teamup status` ran and that
// failed; main exits with it without printing anything more.
type childExit int

func (c childExit) Error() string { return fmt.Sprintf("the core exited with status %d", int(c)) }

// runStatusWithNotice runs the core's `status` and then adds the update
// notice: one line after the status block, or an `updates` field in --json.
// The status block is complete before the release read starts.
func runStatusWithNotice(args []string) error {
	channel, err := readChannel()
	if err != nil {
		return err
	}
	path, err := statusCore()
	if err != nil {
		return err
	}
	jsonOutput := len(args) == 2
	command := exec.Command(path, args...)
	command.Stdin, command.Stderr = os.Stdin, os.Stderr
	var captured bytes.Buffer
	if jsonOutput {
		command.Stdout = &captured
	} else {
		command.Stdout = os.Stdout
	}
	runErr := command.Run()
	if runErr != nil {
		if jsonOutput {
			_, _ = os.Stdout.Write(captured.Bytes())
		}
		var exit *exec.ExitError
		if errors.As(runErr, &exit) {
			// The core's own exit status, or the shell's 128+signal.
			if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				return childExit(128 + int(status.Signal()))
			}
			return childExit(exit.ExitCode())
		}
		return runErr
	}
	var updates []updateNotice
	var difference *releaseDifference
	answered := false
	if selected, err := currentProject(); err == nil {
		difference = projectReleaseDifference(selected.Root, captured.Bytes(), jsonOutput)
		if !jsonOutput && difference != nil {
			_, _ = fmt.Fprintf(os.Stdout, "This project runs Teamup %s; teamup is %s. It moves at the room's next start.\n", difference.Installed, difference.Teamup)
		}
		updates, answered = statusUpdates(selected.Root, channel)
	}
	if !jsonOutput {
		if line := updateLine(updates); answered && line != "" {
			_, _ = fmt.Fprintln(os.Stdout, line)
		}
		return nil
	}
	out := captured.Bytes()
	if difference != nil {
		out = withStatusField(out, "release", difference)
	}
	_, _ = os.Stdout.Write(withUpdatesField(out, updates, answered))
	return nil
}

func projectReleaseDifference(root string, output []byte, jsonOutput bool) *releaseDifference {
	if buildinfo.Version == "dev" {
		return nil
	}
	doc, err := toolchain.Read(root)
	if err != nil || doc.Core.Source == "dir" {
		return nil
	}
	var status runtimecore.Status
	if jsonOutput {
		_ = json.Unmarshal(output, &status)
	} else {
		status, _, _ = runtimecore.InspectPassive(context.Background(), root)
	}
	installed := doc.Core.Version
	if status.State == "running" && status.RunningVersion != "" {
		installed = status.RunningVersion
	}
	if installed == buildinfo.Version {
		return nil
	}
	return &releaseDifference{Installed: installed, Teamup: buildinfo.Version}
}

// withUpdatesField adds `updates` to the core's JSON object, leaving every
// other byte as the core wrote it. Output that isn't an object is returned
// unchanged.
func withUpdatesField(out []byte, updates []updateNotice, answered bool) []byte {
	if !answered {
		return out
	}
	if updates == nil {
		updates = []updateNotice{}
	}
	return withStatusField(out, "updates", updates)
}

func withStatusField(out []byte, name string, value any) []byte {
	if !json.Valid(out) {
		return out
	}
	trimmed := bytes.TrimRight(out, " \t\r\n")
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return out
	}
	field, err := json.Marshal(value)
	if err != nil {
		return out
	}
	body := bytes.TrimRight(trimmed[:len(trimmed)-1], " \t\r\n")
	separator := ","
	if bytes.HasSuffix(body, []byte("{")) {
		separator = ""
	}
	merged := append(append(append([]byte{}, body...), []byte(separator+`"`+name+`":`)...), field...)
	merged = append(merged, '}', '\n')
	if !json.Valid(merged) {
		return out
	}
	return merged
}

func updateLine(updates []updateNotice) string {
	if len(updates) == 0 {
		return ""
	}
	items := make([]string, len(updates))
	for i, u := range updates {
		items[i] = fmt.Sprintf("%s %s → %s", u.Part, u.Installed, u.Newest)
	}
	return "Update available: " + strings.Join(items, ", ") + ". Run: teamup update"
}

// checkForUpdates reads update availability from the cache or one release read. ok is
// false when there is no answer; the caller then shows nothing.
func checkForUpdates(root, channel string) (updates []updateNotice, ok bool) {
	// One bound covers both the installed-version read and the release read.
	ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
	defer cancel()
	part := launcherUpdatePart(ctx)
	if part.installed == "dev" {
		return []updateNotice{}, true
	}
	return updatesFor(ctx, root, channel, []updatePart{part})
}

func updatesFor(ctx context.Context, root, channel string, parts []updatePart) (updates []updateNotice, ok bool) {
	newest, fresh := readUpdateCache(root, channel, time.Now())
	if !fresh {
		names := make([]string, len(parts))
		for i, part := range parts {
			names[i] = part.pkg
		}
		read, err := readNewestVersions(ctx, root, channel, names)
		if err != nil {
			// The old cache stays; there is no answer this time.
			return nil, false
		}
		newest = read
	}
	updates = []updateNotice{}
	for _, part := range parts {
		latest := newest[part.pkg]
		if latest == "" || part.installed == "" || part.installed == "none" {
			continue
		}
		if packageacquire.CompareVersions(latest, part.installed) > 0 {
			updates = append(updates, updateNotice{Part: part.label, Installed: part.installed, Newest: latest})
		}
	}
	return updates, true
}

func runUpdateCheck() error {
	channel, err := readChannel()
	if err != nil {
		return err
	}
	selected, err := currentProject()
	if err != nil && !isNoProject(err) {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
	defer cancel()
	part := launcherUpdatePart(ctx)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("couldn't check the %s releases: %w", channel, err)
	}
	if part.installed == "none" {
		part.installed = buildinfo.Version
	}
	if part.installed == "dev" {
		fmt.Fprintf(os.Stdout, "teamup: built from source (%s); no release check\n", part.installed)
		return nil
	}
	newest, err := readNewestVersions(ctx, selected.Root, channel, []string{part.pkg})
	if err != nil {
		return fmt.Errorf("couldn't check the %s releases: %w", channel, err)
	}
	latest := newest[part.pkg]
	switch {
	case latest == "":
		fmt.Fprintf(os.Stdout, "teamup: no %s release for this computer\n", channel)
	case packageacquire.CompareVersions(latest, part.installed) > 0:
		fmt.Fprintf(os.Stdout, "teamup: %s → %s available\n", part.installed, latest)
	default:
		fmt.Fprintf(os.Stdout, "teamup: up to date (%s)\n", part.installed)
	}
	return nil
}

func readNewestVersions(ctx context.Context, root, channel string, names []string) (map[string]string, error) {
	newest, err := packageacquire.NewestVersions(ctx, nil, os.Getenv("TEAMUP_RELEASE_API_BASE"), channel, names)
	if err != nil {
		return nil, err
	}
	if root != "" {
		writeUpdateCache(root, updateCheckFile{CheckedAt: time.Now().UTC(), Channel: channel, Newest: newest})
	}
	return newest, nil
}

// readUpdateCache returns the cached newest versions when the file is
// readable, was written for channel and less than 24 hours before now. Any
// other file counts as absent.
func readUpdateCache(root, channel string, now time.Time) (map[string]string, bool) {
	data, err := os.ReadFile(updateCheckPath(root))
	if err != nil {
		return nil, false
	}
	var cached updateCheckFile
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&cached) != nil || !atEnd(decoder) || cached.Newest == nil || cached.Channel != channel {
		return nil, false
	}
	age := now.Sub(cached.CheckedAt)
	if age < 0 || age >= updateCheckTTL {
		return nil, false
	}
	return cached.Newest, true
}

func writeUpdateCache(root string, cached updateCheckFile) {
	data, err := json.Marshal(cached)
	if err != nil {
		return
	}
	path := updateCheckPath(root)
	if project.MakePrivateDirectoryTree(filepath.Dir(path)) != nil {
		return
	}
	tmp, err := project.CreatePrivateTemp(filepath.Dir(path), ".update-check-")
	if err != nil {
		return
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if tmp.Close() != nil || os.Chmod(name, 0o600) != nil {
		return
	}
	_ = os.Rename(name, path)
}

// atEnd reports whether nothing but the end of the input follows the value.
func atEnd(decoder *json.Decoder) bool {
	_, err := decoder.Token()
	return errors.Is(err, io.EOF)
}
