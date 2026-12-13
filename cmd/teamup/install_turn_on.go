package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

type installTurnOnError struct{ error }

func publishInstallPlugin(ctx context.Context, selected project.Project, bundle string, source plugininstall.Source, update bool) error {
	if update {
		result, err := plugininstall.InstallBundle(ctx, selected.Root, bundle, source)
		if err == nil {
			reportPluginSelection(result, false)
		}
		return err
	}

	paths, err := localruntime.ResolvePathsForLock(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return err
	}
	lockContext, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	lock, err := localruntime.AcquireLifecycleLock(lockContext, paths.LifecycleLock)
	if err != nil {
		return err
	}
	defer lock.Release()
	result, err := plugininstall.InstallBundleWithTurnOnLocked(ctx, selected.Root, bundle, source)
	if err != nil {
		return err
	}
	pending, err := toolchain.PendingTurnOns(selected.Root)
	if err != nil {
		return installTurnOnError{&toolchain.PendingTurnOnFileError{Err: err}}
	}
	_, turningOn := pending[result.PluginID]
	reportPluginSelection(result, turningOn)
	return applyInstallTurnOns(ctx, installOut, selected.Root, []plugininstall.Result{result})
}

func reportPluginSelection(result plugininstall.Result, turningOn bool) {
	if turningOn {
		_, _ = fmt.Fprintf(installOut, "Selected plugin %s %s (%s).\n", result.PluginID, result.Version, result.Digest)
	} else {
		_, _ = fmt.Fprintf(installOut, "Selected plugin %s %s (%s); enablement and running services are unchanged. Runtime state was not checked; run 'teamup plugin status %s' to inspect the current pin, process, and restart need.\n", result.PluginID, result.Version, result.Digest, result.PluginID)
	}
}

func applyInstallTurnOns(ctx context.Context, out io.Writer, root string, results []plugininstall.Result) error {
	pending, err := toolchain.PendingTurnOns(root)
	if err != nil {
		return installTurnOnError{&toolchain.PendingTurnOnFileError{Err: err}}
	}
	if len(pending) == 0 {
		return nil
	}
	names := make(map[string]string, len(results))
	for _, result := range results {
		names[result.PluginID] = result.DisplayName
	}
	status, state, err := runtimecore.InspectPassive(ctx, root)
	if err == nil && state == runtimecore.PassiveServerAbsent {
		for _, result := range results {
			if _, waiting := pending[result.PluginID]; waiting {
				_, _ = fmt.Fprintf(out, "%s turns on when the room starts.\n", result.DisplayName)
			}
		}
		return nil
	}

	if err == nil {
		err = cli.ApplyPendingTurnOns(ctx, root, status.SocketPath, func(id, failure string) {
			name := names[id]
			if name == "" {
				name = id
			}
			if failure == "" {
				_, _ = fmt.Fprintf(out, "%s is on.\n", name)
			} else {
				_, _ = fmt.Fprintf(out, "%s is installed but didn't start: %s\n", name, failure)
			}
		})
	}
	if err == nil {
		return nil
	}
	var fileErr *toolchain.PendingTurnOnFileError
	if errors.As(err, &fileErr) {
		return installTurnOnError{fileErr}
	}
	remaining, readErr := toolchain.PendingTurnOns(root)
	if readErr != nil {
		return installTurnOnError{&toolchain.PendingTurnOnFileError{Err: readErr}}
	}
	for _, result := range results {
		if _, waiting := remaining[result.PluginID]; waiting {
			reason := strings.TrimSuffix(err.Error(), ".")
			return installTurnOnError{fmt.Errorf("%s is installed but couldn't be turned on: %s. It turns on the next time Teamup reaches the room.", result.DisplayName, reason)}
		}
	}
	return installTurnOnError{err}
}
