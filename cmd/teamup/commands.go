package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/cli"
	"github.com/4piu/agent-teamup/internal/cli/commandset"
	"github.com/4piu/agent-teamup/internal/coreinstall"
	"github.com/4piu/agent-teamup/internal/destroy"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/notices"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func runHelp(args []string) error {
	all := len(args) == 1 && args[0] == "--all"
	if len(args) == 0 || all {
		_, _ = fmt.Fprint(os.Stdout, commandset.Index(all, commandset.Color(os.Stdout)))
		return nil
	}
	topic := strings.Join(args, " ")
	if args[0] != "connector" && topic != "web" && !commandset.Has(topic) {
		return usageError(fmt.Sprintf("unknown help topic %q", topic))
	}
	var page string
	switch args[0] {
	case "init":
		page = "Usage: teamup init [path]\n\nSet up this folder as a Teamup project. No core is installed or server started.\n"
	case "install":
		page = `Usage:
  teamup install --from <dir> [--core] [--plugin <name>]
  teamup install core@latest
  teamup install core@VERSION
  teamup install webui@VERSION
  teamup install <local-path>
  teamup install <https-url> [--sha256 DIGEST]

Install and pin one artifact in an initialized project. Local paths may name
a core executable, plugin bundle directory, or package archive. First-party
release checksums are fetched automatically. --sha256 is optional for an
explicit HTTPS URL; without it, the downloaded hash is pinned but the
publisher is not independently verified. A newly installed service turns on
now if the room is running, or at the next room start. Reinstalling keeps
its current enablement. Client plugins are only selected.
`
	case "self-update":
		page = "Usage: teamup self-update --from <checkout>\n\nBuild and atomically install " + launcherHelpPath() + ".\n"
	case "setup":
		page = "Usage: " + setupUsage + "\n\nSet up the folder, install Teamup and the chosen plugins, connect coding apps and start the room. On a terminal it asks about each plugin and app; --yes takes the defaults.\n"
	case "channel":
		page = "Usage: teamup channel [stable|dev]\n\nShow or set this computer's release channel. Run teamup update to install its newest release.\n"
	case "update":
		page = "Usage: teamup update [--channel stable|dev]\n\nUpdate the teamup command and bring this project's core and installed plugins to that release. --channel sets this computer's release channel first.\n"
	case "web":
		switch topic {
		case "web":
			page = `Usage:
  teamup web <command> [options]

Manage the web page server.

Commands:
  start         Run the web page server in the background.
  stop          Stop the web page server.
  status        Show the web page server's address and pairing code.

Run 'teamup help web <command>' for detailed usage.
`
		case "web start":
			page = "Usage: " + webStartUsage + "\n\nRun the web page server in the background.\n"
		case "web stop":
			page = "Usage: " + webStopUsage + "\n\nStop the web page server.\n"
		case "web status":
			page = "Usage: " + webStatusUsage + "\n\nShow the web page server's address and pairing code.\n"
		}
	case "delete":
		page = "Usage: teamup delete [--dry-run|--yes]\n\nPreview owned targets, then stop the project server and remove app connections and .teamup. It asks for confirmation first. Native harness conversations are preserved.\n"
	case "version":
		page = "Usage: teamup version [--json]\n\nShow manager identity and selected project core, if any.\n"
	case "licenses":
		page = "Usage: teamup licenses\n\nShow manager third-party notices.\n"
	case "help":
		page = "Usage: teamup help [--all | command [subcommand]]\n\nShow manager help without a project or core.\n"
	default:
		if !cli.WriteCommandHelp(os.Stdout, args) {
			return usageError(fmt.Sprintf("unknown help topic %q", topic))
		}
		return nil
	}
	_, _ = fmt.Fprint(os.Stdout, commandset.WrapHelp(page))
	return nil
}

func runVersion(args []string) error {
	if len(args) > 1 || len(args) == 1 && args[0] != "--json" {
		return usageError("usage: teamup version [--json]")
	}
	type versionInfo struct {
		buildinfo.Info
		Dirty          *bool  `json:"dirty,omitempty"`
		Channel        string `json:"channel"`
		UpdateHandover bool   `json:"update_handover"`
	}
	manager := buildinfo.Current()
	identity := buildinfo.CurrentIdentity()
	manager.Commit = identity.Revision
	dirty := identity.Dirty
	result := struct {
		SchemaVersion int             `json:"schema_version"`
		Manager       versionInfo     `json:"manager"`
		Core          *buildinfo.Info `json:"core,omitempty"`
		Status        string          `json:"core_status"`
	}{SchemaVersion: 1, Manager: versionInfo{Info: manager, Dirty: &dirty, UpdateHandover: true}, Status: "no_project"}
	selected, projectErr := currentProject()
	if projectErr == nil {
		result.Status = "invalid"
		path := corePath(selected.Root)
		if _, err := os.Lstat(toolchain.Path(selected.Root)); errors.Is(err, os.ErrNotExist) {
			if _, coreErr := os.Lstat(path); errors.Is(coreErr, os.ErrNotExist) {
				result.Status = "not_installed"
			}
		} else if err == nil && toolchain.VerifyCore(selected.Root, path) == nil {
			if doc, err := toolchain.Read(selected.Root); err == nil {
				result.Status = "selected"
				result.Core = &buildinfo.Info{Name: buildinfo.Name, Version: doc.Core.Version, Commit: doc.Core.Commit, BuildTime: doc.Core.BuildTime}
			}
		}
	} else if !isNoProject(projectErr) {
		result.Status = "invalid"
	}
	if len(args) == 1 {
		channel, err := readChannel()
		if err != nil {
			return err
		}
		result.Manager.Channel = channel
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	_, _ = fmt.Fprintf(os.Stdout, "teamup manager %s; core: %s", result.Manager.Version, result.Status)
	if result.Core != nil {
		_, _ = fmt.Fprintf(os.Stdout, " (%s)", result.Core.Version)
	}
	_, _ = fmt.Fprintln(os.Stdout)
	if projectErr == nil {
		if doc, err := toolchain.Read(selected.Root); err == nil {
			writeOrigins(os.Stdout, doc)
		}
	}
	return nil
}

// writeOrigins prints the core line, then one line per plugin sorted by plugin
// ID.
func writeOrigins(w io.Writer, doc toolchain.Document) {
	writeOrigin(w, "core", doc.Core.Origin)
	ids := make([]string, 0, len(doc.Plugins))
	for id := range doc.Plugins {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		writeOrigin(w, id, doc.Plugins[id].Origin)
	}
}

func writeOrigin(w io.Writer, label string, origin toolchain.Origin) {
	fmt.Fprintf(w, "%s from %s", label, origin.Path)
	if origin.Kind == "dir" && origin.Commit != nil {
		fmt.Fprintf(w, " at %.12s", *origin.Commit)
		if origin.Dirty != nil && *origin.Dirty {
			fmt.Fprint(w, " (uncommitted changes)")
		}
	} else {
		fmt.Fprintf(w, " (%s, origin unknown)", origin.Kind)
	}
	fmt.Fprintln(w)
}

func runLicenses(args []string) error {
	if len(args) != 0 {
		return usageError("usage: teamup licenses")
	}
	return notices.WriteThirdParty(os.Stdout)
}

func runInit(args []string) error {
	if len(args) > 1 {
		return usageError("usage: teamup init [path]")
	}
	path := "."
	if len(args) == 1 {
		path = args[0]
	}
	selected, err := project.Init(context.Background(), path)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stdout, "Initialized Teamup project %s at %s. Run 'teamup install SOURCE' to select a core.\n", selected.Binding.ProjectID, selected.Root)
	return nil
}

func runInstall(args []string) (result error) {
	clearCache := func(root string) {
		var collision *plugininstall.SettingsFileCollisionError
		if !errors.As(result, &collision) {
			clearUpdateCheck(root)
		}
	}
	from, hasFrom, parseErr := parseFrom(args)
	if parseErr != nil {
		return parseErr
	}
	if hasFrom {
		selected, err := currentProject()
		if err != nil {
			return fmt.Errorf("install requires an initialized project: %w", err)
		}
		defer clearCache(selected.Root)
		return installFrom(selected, from)
	}
	for _, arg := range args {
		if arg == "--confirm-protected" {
			return usageError("usage: teamup install SOURCE [--sha256 DIGEST]")
		}
	}
	if len(args) != 1 && !(len(args) == 3 && args[1] == "--sha256") {
		return usageError("usage: teamup install SOURCE [--sha256 DIGEST]")
	}
	selected, err := currentProject()
	if err != nil {
		return fmt.Errorf("install requires an initialized project: %w", err)
	}
	release, err := acquireProject(selected)
	if err != nil {
		return err
	}
	defer release()
	defer clearCache(selected.Root)
	source := args[0]
	if source == "" {
		return usageError("install source is empty")
	}
	if strings.HasPrefix(source, "https://") {
		return installURL(selected, source, optionalSHA(args))
	}
	if strings.Contains(source, "://") {
		return errors.New("only HTTPS package URLs are supported")
	}
	absolute, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		if strings.Contains(source, "@") && !strings.ContainsRune(source, os.PathSeparator) {
			if len(args) == 3 {
				return usageError("--sha256 is for an explicit URL or local archive, not a release selector")
			}
			name, version, _ := strings.Cut(source, "@")
			return installRelease(selected, name, version)
		}
		return err
	}
	info = followedInfo(absolute, info)
	if info.IsDir() {
		if len(args) == 3 {
			return usageError("--sha256 applies to archive/download bytes, not an unpacked plugin directory")
		}
		return installPlugin(selected, absolute, plugininstall.Source{Kind: "local", Reference: absolute}, "", "", false, nil)
	}
	if strings.HasSuffix(source, ".tar.gz") || strings.HasSuffix(source, ".zip") {
		return installArchive(selected, absolute, plugininstall.Source{Kind: "local", Reference: absolute}, optionalSHA(args), "", "", false, nil)
	}
	return coreinstall.Install(coreinstall.Options{ProjectRoot: selected.Root, BinaryPath: absolute,
		ExpectedSHA256: optionalSHA(args), SourceKind: "file", SourceRef: absolute, CallerDir: selected.Root})
}

// followedInfo describes what a link the person made leads to, so a link to a
// plugin folder installs as a folder. A link that leads nowhere keeps its own
// description and is refused later, naming the path.
func followedInfo(path string, info os.FileInfo) os.FileInfo {
	if info.Mode()&os.ModeSymlink == 0 {
		return info
	}
	if followed, err := os.Stat(path); err == nil {
		return followed
	}
	return info
}

// acquireProject takes the project's acquisition lock, which stays held until
// the returned release runs, after the caller's staged downloads are cleaned.
func acquireProject(selected project.Project) (func(), error) {
	paths, err := localruntime.ResolvePathsForLock(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return nil, err
	}
	// Acquisition precedes lifecycle and toolchain locking.
	acquisition, err := localruntime.AcquireLifecycleLock(context.Background(), paths.AcquisitionLock)
	if err != nil {
		return nil, fmt.Errorf("acquire project acquisition lock: %w", err)
	}
	if err := localruntime.PreparePathsAfterLock(paths); err != nil {
		acquisition.Release()
		return nil, err
	}
	removed, err := packageacquire.CleanupStages(filepath.Join(selected.Root, ".teamup"))
	if err != nil {
		acquisition.Release()
		return nil, fmt.Errorf("inspect abandoned package stages: %w", err)
	}
	if len(removed) != 0 {
		_, _ = fmt.Fprintf(os.Stderr, "Removed %d abandoned package acquisition stage(s).\n", len(removed))
	}
	return func() { _ = acquisition.Release() }, nil
}

func optionalSHA(args []string) string {
	if len(args) == 3 {
		return args[2]
	}
	return ""
}

func installURL(selected project.Project, source, expected string) error {
	path, digest, cleanup, err := packageacquire.Download(context.Background(), nil, source,
		filepath.Join(selected.Root, ".teamup"), expected)
	defer cleanup()
	if err != nil {
		return err
	}
	if expected == "" {
		_, _ = fmt.Fprintf(os.Stdout, "Trusting explicit HTTPS source without an independent checksum; downloaded SHA-256 %s.\n", digest)
	}
	return installArchive(selected, path, plugininstall.Source{Kind: "url", Reference: source, ArchiveSHA256: digest}, digest, "", "", false, nil)
}

// installOut receives the progress lines of an install; `teamup update`
// replaces them with its own one line per part.
var installOut io.Writer = os.Stdout

// installReport receives a core install's own report (what was installed, the
// OpenCode plugin note, connectors to reconnect); `teamup update` moves it to
// standard error so standard output keeps one line per part.
var installReport io.Writer = os.Stdout

func launcherReleaseSelector(version string) string {
	if version == "dev" {
		return "latest"
	}
	return version
}

func installRelease(selected project.Project, name, version string) error {
	if name == "" || version == "" {
		return usageError("usage: teamup install PACKAGE@VERSION")
	}
	channel, err := readChannel()
	if err != nil {
		return err
	}
	if version == "latest" {
		version = launcherReleaseSelector(buildinfo.Version)
	}
	if _, err := toolchain.Read(selected.Root); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	release, err := packageacquire.ResolveRelease(context.Background(), nil, os.Getenv("TEAMUP_RELEASE_API_BASE"), channel, name, version)
	if err != nil {
		return err
	}
	return installResolved(selected, name, release, name+"@"+release.Version, false, nil)
}

// installResolved downloads, verifies and installs one resolved release asset.
func installResolved(selected project.Project, name string, release packageacquire.Release, selector string, updateWhileRunning bool, checkParent func() error) error {
	path, digest, cleanup, err := downloadRelease(selected.Root, release, checkParent)
	defer cleanup()
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(installOut, "Resolved %s@%s; verified published SHA-256 %s.\n", name, release.Version, digest)
	return installArchive(selected, path, plugininstall.Source{Kind: "release", Reference: selector, ArchiveSHA256: digest}, digest, release.Version, name, updateWhileRunning, checkParent)
}

func downloadRelease(root string, release packageacquire.Release, checkParent func() error) (string, string, func(), error) {
	expected, err := packageacquire.ReleaseChecksum(context.Background(), nil, release.ChecksumURL, release.ArchiveName)
	if checkParent != nil {
		if parentErr := checkParent(); parentErr != nil {
			return "", "", func() {}, parentErr
		}
	}
	if err != nil {
		return "", "", func() {}, err
	}
	path, digest, cleanup, err := packageacquire.Download(context.Background(), nil, release.ArchiveURL, filepath.Join(root, ".teamup"), expected)
	if checkParent != nil {
		if parentErr := checkParent(); parentErr != nil {
			return "", "", cleanup, parentErr
		}
	}
	return path, digest, cleanup, err
}

type installArtifact struct {
	kind, path, version, name string
	source                    plugininstall.Source
}

func unpackInstallArchive(root, archive string, source plugininstall.Source, expected, version, packageName string) (installArtifact, func(), error) {
	kind, artifact, digest, cleanup, err := packageacquire.Unpack(archive, filepath.Join(root, ".teamup"))
	if err != nil {
		return installArtifact{}, cleanup, err
	}
	if expected != "" && digest != expected {
		return installArtifact{}, cleanup, errors.New("package archive SHA-256 does not match expected digest")
	}
	if kind == "manager" {
		return installArtifact{}, cleanup, errors.New("the teamup command is updated with 'teamup update', not installed into a project")
	}
	if kind == "plugin" && packageName == "core" {
		return installArtifact{}, cleanup, errors.New("core release asset contains a plugin bundle")
	}
	if kind != "plugin" && packageName != "" && packageName != "core" {
		return installArtifact{}, cleanup, errors.New("plugin release asset contains a core executable")
	}
	if source.Kind != "local" {
		source.ArchiveSHA256 = digest
	}
	return installArtifact{kind: kind, path: artifact, version: version, name: packageName, source: source}, cleanup, nil
}

func (artifact installArtifact) coreIdentity() (management.Info, error) {
	identity, err := management.Probe(artifact.path)
	if err != nil {
		return management.Info{}, err
	}
	if artifact.version != "" && identity.Version != artifact.version {
		return management.Info{}, errors.New("core archive version does not match selected release")
	}
	return identity, nil
}

func (artifact installArtifact) coreInstallOptions(root string) coreinstall.Options {
	return coreinstall.Options{ProjectRoot: root, BinaryPath: artifact.path, CallerDir: root,
		SourceKind: artifact.source.Kind, SourceRef: artifact.source.Reference, ArchiveSHA256: artifact.source.ArchiveSHA256}
}

func installArchive(selected project.Project, archive string, source plugininstall.Source, expected, version, packageName string, updateWhileRunning bool, beforeCommit func() error) error {
	artifact, cleanup, err := unpackInstallArchive(selected.Root, archive, source, expected, version, packageName)
	defer cleanup()
	if err != nil {
		return err
	}
	if artifact.kind == "plugin" {
		return installPlugin(selected, artifact.path, artifact.source, version, packageName, updateWhileRunning, beforeCommit)
	}
	if _, err := artifact.coreIdentity(); err != nil {
		return err
	}
	if beforeCommit != nil {
		if err := beforeCommit(); err != nil {
			return err
		}
	}
	options := artifact.coreInstallOptions(selected.Root)
	options.UpdateWhileRunning, options.Out = updateWhileRunning, installReport
	return coreinstall.Install(options)
}

// loadPluginSourceManifest reads the manifest of a plugin folder the person
// chose. The folder is resolved once, and its members are read as the install
// reads them, so a link the person made to a manifest or program is judged
// the same way here as at the copy.
func loadPluginSourceManifest(bundle string) (plugins.Manifest, error) {
	root, err := filepath.EvalSymlinks(bundle)
	if err != nil {
		return plugins.Manifest{}, fmt.Errorf("%s leads nowhere; check the path or the link", bundle)
	}
	return plugins.LoadBundleManifest(root)
}

func installPlugin(selected project.Project, bundle string, source plugininstall.Source, version, packageName string, update bool, beforeCommit func() error) error {
	path, err := toolchain.CoreForLaunch(selected.Root, corePath(selected.Root))
	if err != nil {
		return fmt.Errorf("install a project core before a plugin: %w", err)
	}
	coreInfo, err := management.Probe(path)
	if err != nil {
		return err
	}
	manifest, err := loadPluginSourceManifest(bundle)
	if err != nil {
		return err
	}
	if err := checkPluginRelease(manifest, coreInfo.PluginProtocol, version, packageName); err != nil {
		return err
	}
	if beforeCommit != nil {
		if err := beforeCommit(); err != nil {
			return err
		}
	}
	ctx := context.Background()
	result, startFailure, err := selectInstallPlugin(ctx, selected, bundle, source, manifest, update)
	if err != nil {
		return err
	}
	if result.FirstInstall && !update && result.ComponentKind != plugins.ComponentClient {
		_, _ = fmt.Fprintf(installOut, "Selected plugin %s %s (%s).\n", result.PluginID, result.Version, result.Digest)
		reportInstallEnablement(installOut, result.DisplayName, startFailure)
	} else {
		_, _ = fmt.Fprintf(installOut, "Selected plugin %s %s (%s); enablement and running services are unchanged. Runtime state was not checked; run 'teamup plugin status %s' to inspect the current pin, process, and restart need.\n", result.PluginID, result.Version, result.Digest, result.PluginID)
	}
	cleanupContext, cancelCleanup := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelCleanup()
	cleanup, cleanupErr := plugininstall.CleanupSuperseded(cleanupContext, selected.Root)
	if cleanupErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "Plugin cleanup deferred after successful selection: %v\n", cleanupErr)
	} else if cleanup.Deferred != "" {
		_, _ = fmt.Fprintf(os.Stderr, "Plugin cleanup deferred after successful selection: %s\n", cleanup.Deferred)
	}
	for _, problem := range cleanup.Problems {
		_, _ = fmt.Fprintf(os.Stderr, "Plugin cleanup retained an artifact after successful selection: %s\n", problem)
	}
	return nil
}

// selectInstallPlugin keeps room startup and shutdown from crossing the
// selection and first enablement. A stopped room receives an atomic pending
// enablement with the selection.
func selectInstallPlugin(ctx context.Context, selected project.Project, bundle string, source plugininstall.Source, manifest plugins.Manifest, update bool) (plugininstall.Result, installEnablement, error) {
	if update || manifest.ComponentKind == plugins.ComponentClient {
		result, err := plugininstall.InstallBundle(ctx, selected.Root, bundle, source)
		return result, installEnablement{}, err
	}
	paths, err := localruntime.ResolvePathsForLock(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return plugininstall.Result{}, installEnablement{}, err
	}
	lockContext, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	lock, err := localruntime.AcquireLifecycleLock(lockContext, paths.LifecycleLock)
	if err != nil {
		return plugininstall.Result{}, installEnablement{}, err
	}
	defer lock.Release()

	document, err := toolchain.Read(selected.Root)
	if err != nil {
		return plugininstall.Result{}, installEnablement{}, err
	}
	if _, installed := document.Plugins[manifest.PluginID]; installed {
		result, err := plugininstall.InstallBundleLocked(ctx, selected.Root, bundle, source)
		return result, installEnablement{}, err
	}
	socketPath, err := firstInstallSocket(ctx, selected.Root)
	if err != nil {
		return plugininstall.Result{}, installEnablement{}, err
	}
	if socketPath == "" {
		result, err := plugininstall.InstallBundleForStoppedRoomLocked(ctx, selected.Root, bundle, source)
		return result, installEnablement{pending: true}, err
	}
	result, err := plugininstall.InstallBundleLocked(ctx, selected.Root, bundle, source)
	if err != nil {
		return plugininstall.Result{}, installEnablement{}, err
	}
	return result, enableInstalledPlugin(ctx, result.PluginID, socketPath), nil
}

// firstInstallSocket is called with the lifecycle lock held. An empty path
// means inspection confirmed that the room is stopped.
func firstInstallSocket(ctx context.Context, root string) (string, error) {
	status, _, err := runtimecore.InspectPassive(ctx, root)
	if err != nil {
		return "", fmt.Errorf("check room before turning on plugin: %w", err)
	}
	if status.State == "running" {
		return status.SocketPath, nil
	}
	return "", nil
}

type installEnablement struct {
	pending bool
	failure string
}

func enableInstalledPlugin(ctx context.Context, pluginID, socketPath string) installEnablement {
	if socketPath == "" {
		return installEnablement{pending: true}
	}
	failure, err := cli.EnableInstalledPlugin(ctx, socketPath, pluginID)
	if err != nil {
		failure = err.Error()
	}
	return installEnablement{failure: failure}
}

func reportInstallEnablement(out io.Writer, name string, enabled installEnablement) {
	switch {
	case enabled.pending:
		_, _ = fmt.Fprintf(out, "%s turns on when the room starts.\n", name)
	case enabled.failure != "":
		_, _ = fmt.Fprintf(out, "%s is installed but didn't start: %s\n", name, enabled.failure)
	default:
		_, _ = fmt.Fprintf(out, "%s is on.\n", name)
	}
}

func checkPluginRelease(manifest plugins.Manifest, protocol int, version, packageName string) error {
	if protocol < manifest.Protocol.Min || protocol > manifest.Protocol.Max {
		return errors.New("plugin bundle does not support the selected core's plugin protocol")
	}
	if version != "" || packageName != "" {
		if manifest.PluginVersion != version {
			return errors.New("plugin bundle version does not match selected release")
		}
		if packageName != "" && manifest.PluginID != "teamup."+packageName {
			return errors.New("plugin bundle identity does not match selected release package")
		}
	}
	return nil
}

// Before a core is installed, only the two structural bootstrap files may
// exist.
func runDestroy(args []string) error {
	dryRun, yes := false, false
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			if dryRun {
				return usageError("--dry-run was specified more than once")
			}
			dryRun = true
		case "--yes":
			if yes {
				return usageError("--yes was specified more than once")
			}
			yes = true
		default:
			return usageError("usage: teamup delete [--dry-run|--yes]")
		}
	}
	if dryRun && yes {
		return usageError("--dry-run and --yes cannot be combined")
	}
	selected, err := currentProject()
	if err != nil {
		return err
	}
	if _, err := os.Lstat(toolchain.Path(selected.Root)); err == nil {
		return dispatch(append([]string{"delete"}, args...))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	plan, err := destroy.Preview(context.Background(), selected.Root)
	if err != nil {
		return err
	}
	if plan.RequiresStop {
		return errors.New("project runtime must stop before destruction; selected core is unavailable")
	}
	_, _ = fmt.Fprintf(os.Stdout, "Remove Teamup state at %s (native conversations unaffected):\n", filepath.Join(selected.Root, ".teamup"))
	for _, target := range plan.Targets {
		_, _ = fmt.Fprintf(os.Stdout, "  %s %s\n", target.Action, target.Path)
	}
	for _, path := range plan.RetainedLocks {
		_, _ = fmt.Fprintf(os.Stderr, "teamup: warning: destroy keeps %s\n", path)
	}
	if dryRun {
		return nil
	}
	if !yes {
		_, _ = fmt.Fprint(os.Stdout, "Type yes to destroy this Teamup project: ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			// EOF is accepted only when the buffered answer is exactly yes.
			if strings.TrimSpace(line) != "yes" {
				return fmt.Errorf("read confirmation: %w", err)
			}
		}
		if strings.TrimSpace(line) != "yes" {
			return errors.New("destruction cancelled")
		}
	}
	if err := destroy.Execute(context.Background(), plan); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(os.Stdout, "Teamup project destroyed.")
	return nil
}
