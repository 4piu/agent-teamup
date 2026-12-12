package main

import (
	"bufio"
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
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const updateUsage = "usage: teamup update [--channel stable|dev]"
const continueUpdateArg = "--continue-update"
const updateHandoverFD = "TEAMUP_UPDATE_HANDOVER_FD"
const updateHandoverRequestFD = "TEAMUP_UPDATE_HANDOVER_REQUEST_FD"
const updateProceed = byte(1)

var errUpdateAlreadyReported = errors.New("the updated teamup command reported an update failure")
var errUpdateInterrupted = errors.New("the update was interrupted; run teamup update again")

func updateExitStatus(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	if !errors.Is(err, errUpdateAlreadyReported) && !errors.Is(err, errUpdateInterrupted) {
		_, _ = fmt.Fprintf(stderr, "teamup: %v\n", err)
	}
	return 1
}

// runUpdate brings the teamup command, the core and every installed
// first-party plugin up to the newest release in the project's channel.
// It reports one line per part.
func runUpdate(args []string) error {
	var update updateOptions
	if len(args) > 0 && args[0] == continueUpdateArg {
		handover, err := readUpdateHandover()
		if err != nil {
			return usageError(updateUsage)
		}
		defer handover.close()
		update.handover = handover
		args = args[1:]
	}
	for i := 0; i < len(args); i++ {
		if args[i] != "--channel" || update.channel != "" {
			return usageError(updateUsage)
		}
		if i+1 == len(args) {
			return usageError("--channel must be stable or dev")
		}
		i++
		if !packageacquire.ValidChannel(args[i]) {
			return usageError("--channel must be stable or dev")
		}
		update.channel = args[i]
	}
	if update.handover == nil {
		removeOldLauncher()
	}
	selected, err := currentProject()
	if err != nil {
		return fmt.Errorf("update requires an initialized project: %w", err)
	}
	if update.handover != nil {
		// The parent holds acquisition until this process exits. The pipe
		// authorizes each part and lets us stop if that owner disappears.
		err := updateProject(selected, update, os.Stdout, os.Stderr)
		if errors.Is(err, errUpdateInterrupted) {
			clearUpdateCheck(selected.Root)
		}
		return err
	}
	release, err := acquireProject(selected)
	if err != nil {
		return err
	}
	defer release()
	defer clearUpdateCheck(selected.Root)
	return updateProject(selected, update, os.Stdout, os.Stderr)
}

type updateHandover struct {
	channel     string
	grant       *os.File
	grantReader *bufio.Reader
	request     *os.File
}

func readUpdateHandover() (*updateHandover, error) {
	grant, err := inheritedUpdatePipe(updateHandoverFD)
	if err != nil {
		return nil, err
	}
	request, err := inheritedUpdatePipe(updateHandoverRequestFD)
	if err != nil {
		_ = grant.Close()
		return nil, err
	}
	handover := &updateHandover{grant: grant, grantReader: bufio.NewReaderSize(grant, len("stable")+1), request: request}
	line, err := handover.grantReader.ReadSlice('\n')
	channel, complete := strings.CutSuffix(string(line), "\n")
	if err != nil || !complete || !packageacquire.ValidChannel(channel) {
		handover.close()
		return nil, errors.New("invalid update handover channel")
	}
	handover.channel = channel
	return handover, nil
}

func inheritedUpdatePipe(key string) (*os.File, error) {
	value := os.Getenv(key)
	_ = os.Unsetenv(key)
	pipe, err := parentexit.ReadInherited(value, key)
	if err != nil {
		return nil, err
	}
	if pipe == nil {
		return nil, errors.New("missing update handover pipe")
	}
	info, err := pipe.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		_ = pipe.Close()
		return nil, errors.New("invalid update handover pipe")
	}
	return pipe, nil
}

func (handover *updateHandover) close() {
	_ = handover.request.Close()
	_ = handover.grant.Close()
}

func (handover *updateHandover) checkParent() error {
	if handover == nil {
		return nil
	}
	if _, err := handover.request.Write([]byte{updateProceed}); err != nil {
		return errUpdateInterrupted
	}
	response, err := handover.grantReader.ReadByte()
	if err != nil || response != updateProceed {
		return errUpdateInterrupted
	}
	return nil
}

// installedManagerVersion is the version of the teamup command that
// `teamup update` replaces, ~/.local/bin/teamup, or "none".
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
// ID.
func updateParts(ctx context.Context, doc toolchain.Document, pinned bool) []updatePart {
	return append([]updatePart{launcherUpdatePart(ctx)}, remainingUpdateParts(doc, pinned)...)
}

func launcherUpdatePart(ctx context.Context) updatePart {
	return updatePart{"teamup", "teamup", installedManagerVersionCtx(ctx)}
}

func remainingUpdateParts(doc toolchain.Document, pinned bool) []updatePart {
	parts := []updatePart{{"core", "core", ""}}
	if pinned {
		parts[0].installed = doc.Core.Version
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

type updateOptions struct {
	channel  string
	handover *updateHandover
}

func updateProject(selected project.Project, update updateOptions, stdout, stderr io.Writer) error {
	channel := update.channel
	apiBase := os.Getenv("TEAMUP_RELEASE_API_BASE")
	doc, readErr := toolchain.Read(selected.Root)
	pinned := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	if update.handover == nil && pinned && channel != "" && doc.Channel != channel {
		if err := toolchain.Update(selected.Root, func(d *toolchain.Document) error { d.Channel = channel; return nil }); err != nil {
			return err
		}
	}
	effective := channel
	if update.handover != nil {
		effective = update.handover.channel
	}
	if effective == "" {
		effective = doc.ReleaseChannel()
	}
	parts := remainingUpdateParts(doc, pinned)
	savedInstallOut, savedReport := installOut, installReport
	installOut, installReport = io.Discard, stderr
	defer func() { installOut, installReport = savedInstallOut, savedReport }()
	failed := false
	if update.handover == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		launcher := launcherUpdatePart(ctx)
		cancel()
		line, launcherCopy, err := updateOne(selected, apiBase, effective, launcher, "", nil)
		if err != nil {
			failed = true
			var older *olderLauncherRunning
			if errors.As(err, &older) {
				_, _ = fmt.Fprintln(stderr, older)
			} else {
				_, _ = fmt.Fprintf(stderr, "%s: %v\n", launcher.label, err)
			}
		} else {
			_, _ = fmt.Fprintln(stdout, line)
			if launcherCopy != "" {
				defer os.RemoveAll(filepath.Dir(launcherCopy))
				err := continueInUpdatedLauncher(launcherCopy, selected.Root, effective, update, stdout, stderr)
				if err == nil || errors.Is(err, errUpdateAlreadyReported) {
					return err
				}
				for _, part := range parts {
					_, _ = fmt.Fprintf(stderr, "%s: the updated teamup command couldn't be started: %v\n", part.label, err)
				}
				return errors.New("update did not finish")
			}
		}
	}
	initialChannel := ""
	if !pinned {
		initialChannel = channel
	}
	for i, part := range parts {
		line, _, err := updateOne(selected, apiBase, effective, part, initialChannel, update.handover.checkParent)
		if errors.Is(err, errUpdateInterrupted) {
			for _, remaining := range parts[i:] {
				_, _ = fmt.Fprintf(stderr, "%s: %v\n", remaining.label, errUpdateInterrupted)
			}
			return errUpdateInterrupted
		}
		if err != nil {
			failed = true
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", part.label, err)
			continue
		}
		_, _ = fmt.Fprintln(stdout, line)
	}
	if failed {
		return errors.New("update did not finish")
	}
	return nil
}

func continueInUpdatedLauncher(launcher, root, effective string, update updateOptions, stdout, stderr io.Writer) error {
	grantReader, grantWriter, err := os.Pipe()
	if err != nil {
		return err
	}
	defer grantReader.Close()
	defer grantWriter.Close()
	requestReader, requestWriter, err := os.Pipe()
	if err != nil {
		return err
	}
	defer requestReader.Close()
	defer requestWriter.Close()
	args := []string{"update", continueUpdateArg}
	if update.channel != "" {
		args = append(args, "--channel", update.channel)
	}
	command := exec.Command(launcher, args...)
	command.Dir = root
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, stdout, stderr
	if err := parentexit.Inherit(command, grantReader, updateHandoverFD); err != nil {
		return err
	}
	if err := parentexit.Inherit(command, requestWriter, updateHandoverRequestFD); err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	_ = grantReader.Close()
	_ = requestWriter.Close()
	if _, err := io.WriteString(grantWriter, effective+"\n"); err != nil {
		_ = grantWriter.Close()
		_ = command.Wait()
		return err
	}
	// A child must ask for permission at each boundary. A queued grant
	// cannot tell a resumed child that a parent already gone is still alive.
	served := make(chan struct{})
	go func() {
		defer close(served)
		defer grantWriter.Close()
		serveUpdateHandover(requestReader, grantWriter)
	}()
	waitErr := command.Wait()
	_ = requestReader.Close()
	<-served
	if waitErr != nil {
		return errUpdateAlreadyReported
	}
	return nil
}

func serveUpdateHandover(request io.Reader, grant io.Writer) {
	var message [1]byte
	for {
		if _, err := io.ReadFull(request, message[:]); err != nil || message[0] != updateProceed {
			return
		}
		if _, err := grant.Write(message[:]); err != nil {
			return
		}
	}
}

func updateOne(selected project.Project, apiBase, channel string, part updatePart, initialChannel string, checkParent func() error) (string, string, error) {
	if checkParent != nil {
		if err := checkParent(); err != nil {
			return "", "", err
		}
	}
	release, err := packageacquire.ResolveRelease(context.Background(), nil, apiBase, channel, part.pkg, "latest")
	if checkParent != nil {
		if parentErr := checkParent(); parentErr != nil {
			return "", "", parentErr
		}
	}
	if errors.Is(err, packageacquire.ErrReleaseNotFound) {
		return fmt.Sprintf("%s: no %s release for this computer", part.label, channel), "", nil
	}
	if err != nil {
		return "", "", err
	}
	if release.Version == part.installed {
		return fmt.Sprintf("%s: up to date (%s)", part.label, part.installed), "", nil
	}
	launcherCopy := ""
	if part.pkg == "teamup" {
		launcherCopy, err = installManager(selected, release)
	} else {
		err = installResolved(selected, part.pkg, release, part.pkg+"@"+release.Version, initialChannel, checkParent)
	}
	if err != nil {
		return "", "", err
	}
	old := part.installed
	if old == "" {
		old = "none"
	}
	return fmt.Sprintf("%s: %s → %s", part.label, old, release.Version), launcherCopy, nil
}

// installManager replaces ~/.local/bin/teamup atomically with a release's
// command, after its checksum and its own version report check out.
func installManager(selected project.Project, release packageacquire.Release) (string, error) {
	expected, err := packageacquire.ReleaseChecksum(context.Background(), nil, release.ChecksumURL, release.ArchiveName)
	if err != nil {
		return "", err
	}
	stateDir := filepath.Join(selected.Root, ".teamup")
	path, _, cleanup, err := packageacquire.Download(context.Background(), nil, release.ArchiveURL, stateDir, expected)
	defer cleanup()
	if err != nil {
		return "", err
	}
	kind, artifact, _, cleanupUnpack, err := packageacquire.Unpack(path, stateDir)
	defer cleanupUnpack()
	if err != nil {
		return "", err
	}
	if kind != "manager" {
		return "", errors.New("the release asset is not a teamup command")
	}
	canHandOver, err := checkReleasedManager(artifact, release.Version)
	if err != nil {
		return "", err
	}
	target, err := launcherPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), launcherTempPattern())
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	source, err := os.Open(artifact)
	if err != nil {
		_ = tmp.Close()
		return "", err
	}
	_, copyErr := io.Copy(tmp, source)
	_ = source.Close()
	if closeErr := tmp.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		return "", copyErr
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		return "", err
	}
	var launcherCopy string
	if canHandOver {
		// Keep a private copy of the executable that passed the probe. The
		// shared launcher can change immediately after publication.
		dir, err := project.CreatePrivateTempDirectory(stateDir, ".update-launcher-")
		if err != nil {
			return "", err
		}
		launcherCopy = filepath.Join(dir, filepath.Base(target))
		if err := copyFile(artifact, launcherCopy, 0755); err != nil {
			_ = os.RemoveAll(dir)
			return "", err
		}
	}
	if err := publishLauncher(tmpName, target); err != nil {
		if launcherCopy != "" {
			_ = os.RemoveAll(filepath.Dir(launcherCopy))
		}
		return "", err
	}
	if !pathContains(filepath.Dir(target)) {
		_, _ = fmt.Fprintln(os.Stderr, launcherPathHint(target))
	}
	return launcherCopy, nil
}

// checkReleasedManager refuses a download that doesn't run as the teamup
// command of the release's version. It also reads the capability needed to
// continue the update in that command.
func checkReleasedManager(path, version string) (bool, error) {
	broken := errors.New("the downloaded teamup command doesn't run")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version", "--json").Output()
	if err != nil {
		return false, broken
	}
	var info struct {
		Manager struct {
			Name           string `json:"name"`
			Version        string `json:"version"`
			UpdateHandover bool   `json:"update_handover"`
		} `json:"manager"`
	}
	if json.Unmarshal(out, &info) != nil || info.Manager.Name != "teamup" {
		return false, broken
	}
	if info.Manager.Version != version {
		return false, errors.New("the downloaded teamup command doesn't match the selected release")
	}
	return info.Manager.UpdateHandover, nil
}
