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
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/toolchain"

	"github.com/4piu/agent-teamup/internal/project"
)

// Update notice. The bounds are internal and documented in
// The answer is reused for 24 hours and a read takes at most
// 5 seconds in total.
const (
	updateCheckTTL     = 24 * time.Hour
	updateCheckTimeout = 5 * time.Second
)

type updateNotice struct {
	Part      string `json:"part"`
	Installed string `json:"installed"`
	Newest    string `json:"newest"`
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
	answered := false
	if selected, err := currentProject(); err == nil {
		updates, answered = statusUpdates(selected.Root)
	}
	if !jsonOutput {
		if line := updateLine(updates); answered && line != "" {
			_, _ = fmt.Fprintln(os.Stdout, line)
		}
		return nil
	}
	_, _ = os.Stdout.Write(withUpdatesField(captured.Bytes(), updates, answered))
	return nil
}

// withUpdatesField adds `updates` to the core's JSON object, leaving every
// other byte as the core wrote it. Output that isn't an object is returned
// unchanged.
func withUpdatesField(out []byte, updates []updateNotice, answered bool) []byte {
	if !answered || !json.Valid(out) {
		return out
	}
	trimmed := bytes.TrimRight(out, " \t\r\n")
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return out
	}
	if updates == nil {
		updates = []updateNotice{}
	}
	field, err := json.Marshal(updates)
	if err != nil {
		return out
	}
	body := bytes.TrimRight(trimmed[:len(trimmed)-1], " \t\r\n")
	separator := ","
	if bytes.HasSuffix(body, []byte("{")) {
		separator = ""
	}
	merged := append(append(append([]byte{}, body...), []byte(separator+`"updates":`)...), field...)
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
func checkForUpdates(root string) (updates []updateNotice, ok bool) {
	doc, err := toolchain.Read(root)
	if err != nil {
		return nil, false
	}
	// One 5 s bound covers the whole check: the installed-version read and
	// the release read. A part whose installed version can't be
	// read inside it is left out.
	ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
	defer cancel()
	// Keep release lookup and cache coverage the same for every installed part.
	updates, ok = updatesFor(ctx, root, doc.ReleaseChannel(), updateParts(ctx, doc, true))
	return slices.DeleteFunc(updates, func(notice updateNotice) bool {
		switch notice.Part {
		case "teamup":
			return notice.Installed == "dev"
		case "core":
			return doc.Core.Source == "dir"
		default:
			return doc.Plugins[notice.Part].Source == "dir"
		}
	}), ok
}

func updatesFor(ctx context.Context, root, channel string, parts []updatePart) (updates []updateNotice, ok bool) {
	newest, fresh := readUpdateCache(root, channel, time.Now())
	if !fresh {
		names := make([]string, len(parts))
		for i, part := range parts {
			names[i] = part.pkg
		}
		read, err := packageacquire.NewestVersions(ctx, nil, os.Getenv("TEAMUP_RELEASE_API_BASE"), channel, names)
		if err != nil {
			// The old cache stays; there is no answer this time.
			return nil, false
		}
		newest = read
		writeUpdateCache(root, updateCheckFile{CheckedAt: time.Now().UTC(), Channel: channel, Newest: newest})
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
