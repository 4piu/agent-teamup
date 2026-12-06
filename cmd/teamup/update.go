package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const updateUsage = "usage: teamup update [--channel stable|dev]"

// runUpdate brings the teamup command, the core and every installed
// first-party plugin up to the newest release in the project's channel
// (AT-505 RC-9). It reports one line per part.
func runUpdate(args []string) error {
	channel := ""
	for i := 0; i < len(args); i++ {
		if args[i] != "--channel" || channel != "" {
			return usageError(updateUsage)
		}
		if i+1 == len(args) {
			return usageError("--channel must be stable or dev")
		}
		i++
		if !packageacquire.ValidChannel(args[i]) {
			return usageError("--channel must be stable or dev")
		}
		channel = args[i]
	}
	removeOldLauncher()
	selected, err := currentProject()
	if err != nil {
		return fmt.Errorf("update requires an initialized project: %w", err)
	}
	release, err := acquireProject(selected)
	if err != nil {
		return err
	}
	defer release()
	defer clearUpdateCheck(selected.Root)
	return updateProject(selected, channel, os.Stdout, os.Stderr)
}

// installedManagerVersion is the version of the teamup command that
// `teamup update` replaces, ~/.local/bin/teamup (RC-9), or "none".
func installedManagerVersion() string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return installedManagerVersionCtx(ctx)
}

// installedManagerVersionCtx is installedManagerVersion inside ctx's deadline.
func installedManagerVersionCtx(ctx context.Context) string {
	target, err := launcherPath()
	if err != nil {
		return "none"
	}
	out, err := exec.CommandContext(ctx, target, "version", "--json").Output()
	if err != nil {
		return "none"
	}
	var info struct {
		Manager struct {
			Version string `json:"version"`
		} `json:"manager"`
	}
	if json.Unmarshal(out, &info) != nil || info.Manager.Version == "" {
		return "none"
	}
	return info.Manager.Version
}

type updatePart struct {
	label, pkg, installed string
}

// updateParts lists what `teamup update` and the update notice cover, in
// order: the teamup command, the core, then installed first-party plugins by
// ID (install.md §6a).
func updateParts(ctx context.Context, doc toolchain.Document, pinned bool) []updatePart {
	parts := []updatePart{{"teamup", "teamup", installedManagerVersionCtx(ctx)}, {"core", "core", ""}}
	if pinned {
		parts[1].installed = doc.Core.Version
		ids := make([]string, 0, len(doc.Plugins))
		for id := range doc.Plugins {
			if name := strings.TrimPrefix(id, "teamup."); name != id && (name == "webui" || name == "session-manager") {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			parts = append(parts, updatePart{id, strings.TrimPrefix(id, "teamup."), doc.Plugins[id].Version})
		}
	}
	return parts
}

func updateProject(selected project.Project, channel string, stdout, stderr io.Writer) error {
	apiBase := os.Getenv("TEAMUP_RELEASE_API_BASE")
	doc, readErr := toolchain.Read(selected.Root)
	pinned := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if pinned && channel != "" && doc.Channel != channel {
		if err := toolchain.Update(selected.Root, func(d *toolchain.Document) error { d.Channel = channel; return nil }); err != nil {
			return err
		}
	}
	effective := channel
	if effective == "" {
		effective = doc.ReleaseChannel()
	}
	tenSeconds, cancelParts := context.WithTimeout(context.Background(), 10*time.Second)
	parts := updateParts(tenSeconds, doc, pinned)
	cancelParts()
	savedInstallOut, savedReport := installOut, installReport
	installOut, installReport = io.Discard, stderr
	defer func() { installOut, installReport = savedInstallOut, savedReport }()
	failed := false
	for _, part := range parts {
		line, err := updateOne(selected, apiBase, effective, part)
		if err != nil {
			failed = true
			var older *olderLauncherRunning
			if errors.As(err, &older) {
				_, _ = fmt.Fprintln(stderr, older)
			} else {
				_, _ = fmt.Fprintf(stderr, "%s: %v\n", part.label, err)
			}
			continue
		}
		_, _ = fmt.Fprintln(stdout, line)
		if part.pkg == "core" && !pinned && channel != "" {
			// A project without a pin has nowhere to record the channel until
			// its core is installed.
			if err := toolchain.Update(selected.Root, func(d *toolchain.Document) error { d.Channel = channel; return nil }); err != nil {
				failed = true
				_, _ = fmt.Fprintf(stderr, "channel: %v\n", err)
			}
		}
	}
	if failed {
		return errors.New("update did not finish")
	}
	return nil
}

func updateOne(selected project.Project, apiBase, channel string, part updatePart) (string, error) {
	release, err := packageacquire.ResolveRelease(context.Background(), nil, apiBase, channel, part.pkg, "latest")
	if errors.Is(err, packageacquire.ErrReleaseNotFound) {
		return fmt.Sprintf("%s: no %s release for this computer", part.label, channel), nil
	}
	if err != nil {
		return "", err
	}
	if release.Version == part.installed {
		return fmt.Sprintf("%s: up to date (%s)", part.label, part.installed), nil
	}
	if part.pkg == "teamup" {
		err = installManager(selected, release)
	} else {
		err = installResolved(selected, part.pkg, release, part.pkg+"@"+release.Version)
	}
	if err != nil {
		return "", err
	}
	old := part.installed
	if old == "" {
		old = "none"
	}
	return fmt.Sprintf("%s: %s → %s", part.label, old, release.Version), nil
}

// installManager replaces ~/.local/bin/teamup atomically with a release's
// command, after its checksum and its own version report check out.
func installManager(selected project.Project, release packageacquire.Release) error {
	expected, err := packageacquire.ReleaseChecksum(context.Background(), nil, release.ChecksumURL, release.ArchiveName)
	if err != nil {
		return err
	}
	stateDir := filepath.Join(selected.Root, ".teamup")
	path, _, cleanup, err := packageacquire.Download(context.Background(), nil, release.ArchiveURL, stateDir, expected)
	defer cleanup()
	if err != nil {
		return err
	}
	kind, artifact, _, cleanupUnpack, err := packageacquire.Unpack(path, stateDir)
	defer cleanupUnpack()
	if err != nil {
		return err
	}
	if kind != "manager" {
		return errors.New("the release asset is not a teamup command")
	}
	if err := checkReleasedManager(artifact, release.Version); err != nil {
		return err
	}
	target, err := launcherPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), launcherTempPattern())
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	source, err := os.Open(artifact)
	if err != nil {
		_ = tmp.Close()
		return err
	}
	_, copyErr := io.Copy(tmp, source)
	_ = source.Close()
	if closeErr := tmp.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		return copyErr
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return err
	}
	if err := publishLauncher(tmpName, target); err != nil {
		return err
	}
	if !pathContains(filepath.Dir(target)) {
		_, _ = fmt.Fprintln(os.Stderr, launcherPathHint(target))
	}
	return nil
}

// checkReleasedManager refuses a download that doesn't run as the teamup
// command of the release's version, so it never replaces the working one.
func checkReleasedManager(path, version string) error {
	broken := errors.New("the downloaded teamup command doesn't run")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version", "--json").Output()
	if err != nil {
		return broken
	}
	var info struct {
		Manager struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"manager"`
	}
	if json.Unmarshal(out, &info) != nil || info.Manager.Name != "teamup" {
		return broken
	}
	if info.Manager.Version != version {
		return errors.New("the downloaded teamup command doesn't match the selected release")
	}
	return nil
}
