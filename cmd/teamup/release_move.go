package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/coreinstall"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func moveBeforeCommand(command string) bool {
	switch command {
	case "stop", "status", "check", "config", "backup":
		return false
	default:
		return true
	}
}

func projectMoveParts(doc toolchain.Document, version string) []updatePart {
	if version == "dev" || doc.Core.Source == "dir" {
		return nil
	}
	var move []updatePart
	for _, part := range remainingUpdateParts(doc, true) {
		if part.installed != version && doc.Plugins[part.label].Source != "dir" {
			move = append(move, part)
		}
	}
	return move
}

func moveBeforeCore(command string) error {
	if !moveBeforeCommand(command) || buildinfo.Version == "dev" {
		return nil
	}
	selected, err := currentProject()
	if err != nil {
		return nil // Core preparation reports the original project error.
	}
	doc, err := toolchain.Read(selected.Root)
	if err != nil || len(projectMoveParts(doc, buildinfo.Version)) == 0 {
		return nil
	}
	_, state, _ := runtimecore.InspectPassive(context.Background(), selected.Root)
	if state != runtimecore.PassiveServerAbsent {
		return nil
	}
	channel, err := readChannel()
	if err != nil {
		return err
	}
	if err := moveProject(selected, buildinfo.Version, channel, os.Stderr); err != nil {
		installed := doc.Core.Version
		if current, readErr := toolchain.Read(selected.Root); readErr == nil {
			installed = current.Core.Version
		}
		_, _ = fmt.Fprintf(os.Stderr, "teamup: couldn't move this project to Teamup %s: %v. It starts on %s; run teamup update to try again.\n", buildinfo.Version, err, installed)
	}
	return nil
}

func moveProject(selected project.Project, version, channel string, out io.Writer) error {
	release, err := acquireProject(selected)
	if err != nil {
		return err
	}
	defer release()

	doc, err := toolchain.Read(selected.Root)
	if err != nil {
		return err
	}
	parts := projectMoveParts(doc, version)
	if len(parts) == 0 {
		return nil
	}
	paths, err := localruntime.ResolvePathsForLock(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	lifecycle, err := localruntime.AcquireLifecycleLock(ctx, paths.LifecycleLock)
	cancel()
	if err != nil {
		return err
	}
	defer lifecycle.Release()
	// A connector or a previous launcher may have started the room while
	// this launcher waited for the locks.
	_, state, err := runtimecore.InspectPassive(context.Background(), selected.Root)
	if err != nil || state != runtimecore.PassiveServerAbsent {
		return err
	}

	_, _ = fmt.Fprintf(out, "Moving this project to Teamup %s…\n", version)
	staged, cleanup, err := stageProjectMove(selected.Root, version, channel, parts, doc)
	defer cleanup()
	if err != nil {
		return err
	}
	var activation coreinstall.Activation
	defer func() {
		if !activation.At.IsZero() {
			coreinstall.ReportInstalled(out, selected.Root, activation)
		}
	}()
	for i, artifact := range staged {
		if artifact.kind == "plugin" {
			_, err = plugininstall.InstallBundleLocked(context.Background(), selected.Root, artifact.path, artifact.source)
		} else {
			options := artifact.coreInstallOptions(selected.Root)
			options.LifecycleLockHeld, options.Activation = true, &activation
			err = coreinstall.Install(options)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", parts[i].label, err)
		}
		clearUpdateCheck(selected.Root)
		_, _ = fmt.Fprintf(out, "%s: %s → %s\n", parts[i].label, parts[i].installed, version)
	}
	plugininstall.MaintainLocked(context.Background(), selected.Root, out)
	return nil
}

func stageProjectMove(root, version, channel string, parts []updatePart, doc toolchain.Document) ([]installArtifact, func(), error) {
	var staged []installArtifact
	var cleanups []func()
	cleanup := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}
	apiBase := os.Getenv("TEAMUP_RELEASE_API_BASE")
	protocol := 0
	for _, part := range parts {
		release, err := packageacquire.ResolveRelease(context.Background(), nil, apiBase, channel, part.pkg, version)
		if err != nil {
			return nil, cleanup, fmt.Errorf("%s: %w", part.label, err)
		}
		path, digest, cleanDownload, err := downloadRelease(root, release, nil)
		cleanups = append(cleanups, cleanDownload)
		if err != nil {
			return nil, cleanup, fmt.Errorf("%s: %w", part.label, err)
		}
		source := plugininstall.Source{Kind: "release", Reference: part.pkg + "@" + version}
		artifact, cleanUnpack, err := unpackInstallArchive(root, path, source, digest, version, part.pkg)
		cleanups = append(cleanups, cleanUnpack)
		if err == nil {
			protocol, err = checkMoveArtifact(root, artifact, protocol, doc)
		}
		if err != nil {
			return nil, cleanup, fmt.Errorf("%s: %w", part.label, err)
		}
		staged = append(staged, artifact)
	}
	return staged, cleanup, nil
}

func checkMoveArtifact(root string, artifact installArtifact, protocol int, doc toolchain.Document) (int, error) {
	if artifact.kind != "plugin" {
		info, err := artifact.coreIdentity()
		if err != nil {
			return 0, err
		}
		if err := checkEntryProtocol(info, "<folder>"); err != nil {
			return 0, err
		}
		build, err := toolchain.ProbeCore(artifact.path)
		if err != nil {
			return 0, err
		}
		if build.Version != artifact.version {
			return 0, fmt.Errorf("core build version %s does not match selected release %s", build.Version, artifact.version)
		}
		return info.PluginProtocol, nil
	}
	if protocol == 0 {
		path := corePath(root)
		if err := toolchain.VerifyCore(root, path); err != nil {
			return 0, err
		}
		info, err := management.Probe(path)
		if err != nil {
			return 0, err
		}
		protocol = info.PluginProtocol
	}
	manifest, err := plugininstall.CheckBundle(context.Background(), artifact.path)
	if err != nil {
		return 0, err
	}
	if err := checkPluginRelease(manifest, protocol, artifact.version, artifact.name); err != nil {
		return 0, err
	}
	return protocol, plugininstall.CheckSettingsFileNames(doc.Plugins, manifest.PluginID)
}
