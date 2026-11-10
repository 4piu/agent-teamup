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
	"github.com/4piu/agent-teamup/internal/coreinstall"
	"github.com/4piu/agent-teamup/internal/destroy"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/notices"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const commandIndex = `Teamup manages one project-local agent chatroom.

Usage:
  teamup <command> [arguments]
  teamup help [command [subcommand...]]

Manager commands:
  init       Create the project binding only.
  install    Install and pin a project core or plugin.
  self-update Build and atomically replace the user-scope entry.
  protect    Show or change project install protection.
  enable     Enable a selected service or connector plugin.
  disable    Disable a selected service or connector plugin.
  configure  Guide first-party plugin settings in this project.
  destroy    Preview or remove Teamup project state.
  version    Show manager and selected core identity.
  licenses   Show manager third-party notices.
  help       Show this index or contextual command help.

Core commands (available after installing a core):
  server, chat, connector, plugin, worker, webui, service, diagnostics

Start with 'teamup init', then 'teamup install --from /path/to/teamup'.
`

func runHelp(args []string) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(os.Stdout, commandIndex)
		return nil
	}
	if len(args) > 1 && args[0] != "server" && args[0] != "chat" && args[0] != "connector" && args[0] != "plugin" && args[0] != "service" && args[0] != "worker" {
		return usageError(fmt.Sprintf("unknown help topic %q", strings.Join(args, " ")))
	}
	var page string
	switch args[0] {
	case "init":
		page = "Usage: teamup init [path]\n\nCreate or reuse a project binding. No core is installed or server started.\n"
	case "install":
		page = `Usage:
  teamup install --from <dir> [--core] [--plugin <name>] [--confirm-protected]
  teamup install core@latest
  teamup install core@VERSION
  teamup install webui@VERSION
  teamup install <local-path>
  teamup install <https-url> [--sha256 DIGEST]

Install and pin one artifact in an initialized project. Local paths may name
a core executable, plugin bundle directory, or package archive. First-party
release checksums are fetched automatically. --sha256 is optional for an
explicit HTTPS URL; without it, the downloaded hash is pinned but the
publisher is not independently verified. Installing a plugin changes its
selection only; existing enablement and running services are unchanged.
`
	case "self-update":
		page = "Usage: teamup self-update --from <checkout>\n\nBuild and atomically install ~/.local/bin/teamup.\n"
	case "protect":
		page = "Usage: teamup protect [on|off]\n\nShow or change this project's install protection.\n"
	case "destroy":
		page = "Usage: teamup destroy [--dry-run|--yes]\n\nPreview and remove project-owned state after confirmation. Native harness conversations are preserved.\n"
	case "version":
		page = "Usage: teamup version [--json]\n\nShow manager identity and selected project core, if any.\n"
	case "licenses":
		page = "Usage: teamup licenses\n\nShow manager third-party notices.\n"
	case "help":
		page = "Usage: teamup help [command [subcommand...]]\n\nShow manager help without a project or core.\n"
	case "enable":
		page = "Usage: teamup enable <plugin-id> [--json]\n\nReview exact plugin permissions and managed adapters, guide missing first-party setup, then enable and start a service once.\n"
	case "disable":
		page = "Usage: teamup disable <plugin-id> [--yes] [--json]\n\nRevoke a plugin and stop its service; session manager requires confirmation.\n"
	case "configure":
		page = "Usage: teamup configure <plugin-id> [--json]\n\nEdit supported first-party plugin settings without silently restarting a service.\n"
	case "server", "chat", "connector", "plugin", "worker", "webui", "service", "diagnostics":
		return dispatch(append([]string{"help"}, args...))
	default:
		return usageError(fmt.Sprintf("unknown help topic %q", strings.Join(args, " ")))
	}
	_, _ = fmt.Fprint(os.Stdout, page)
	return nil
}

func runVersion(args []string) error {
	if len(args) > 1 || len(args) == 1 && args[0] != "--json" {
		return usageError("usage: teamup version [--json]")
	}
	type versionInfo struct {
		buildinfo.Info
		Dirty *bool `json:"dirty,omitempty"`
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
	}{SchemaVersion: 1, Manager: versionInfo{Info: manager, Dirty: &dirty}, Status: "no_project"}
	if selected, err := currentProject(); err == nil {
		path := corePath(selected.Root)
		if _, err := os.Lstat(toolchain.Path(selected.Root)); errors.Is(err, os.ErrNotExist) {
			if _, coreErr := os.Lstat(path); errors.Is(coreErr, os.ErrNotExist) {
				result.Status = "not_installed"
			} else {
				result.Status = "invalid"
			}
		} else if err != nil {
			result.Status = "invalid"
		} else if err := toolchain.VerifyCore(selected.Root, path); err != nil {
			result.Status = "invalid"
		} else if doc, err := toolchain.Read(selected.Root); err == nil {
			result.Status = "selected"
			result.Core = &buildinfo.Info{Name: buildinfo.Name, Version: doc.Core.Version, Commit: doc.Core.Commit, BuildTime: doc.Core.BuildTime}
		}
	} else if !isNoProject(err) {
		return err
	}
	if len(args) == 1 {
		return json.NewEncoder(os.Stdout).Encode(result)
	}
	_, _ = fmt.Fprintf(os.Stdout, "teamup manager %s; core: %s", result.Manager.Version, result.Status)
	if result.Core != nil {
		_, _ = fmt.Fprintf(os.Stdout, " (%s)", result.Core.Version)
	}
	_, _ = fmt.Fprintln(os.Stdout)
	if selected, err := currentProject(); err == nil {
		if doc, err := toolchain.Read(selected.Root); err == nil {
			writeOrigins(os.Stdout, doc)
		}
	}
	return nil
}

// writeOrigins prints the core line, then one line per plugin sorted by plugin
// ID (install.md §8 rule 2).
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

func runInstall(args []string) error {
	from, hasFrom, parseErr := parseFrom(args)
	if parseErr != nil {
		return parseErr
	}
	if hasFrom {
		selected, err := currentProject()
		if err != nil {
			return fmt.Errorf("install requires an initialized project: %w", err)
		}
		return installFrom(selected, from)
	}
	confirm := false
	if len(args) > 0 && args[len(args)-1] == "--confirm-protected" {
		confirm = true
		args = args[:len(args)-1]
	}
	if len(args) != 1 && !(len(args) == 3 && args[1] == "--sha256") {
		return usageError("usage: teamup install SOURCE [--sha256 DIGEST]")
	}
	selected, err := currentProject()
	if err != nil {
		return fmt.Errorf("install requires an initialized project: %w", err)
	}
	if selected.Binding.Protected && !confirm {
		return errors.New("This project is protected. Add --confirm-protected to install into it.")
	}
	if selected.Binding.Protected {
		return errors.New("This build's origin is unknown. A protected project only takes builds made with --from.")
	}
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return err
	}
	// Acquisition precedes lifecycle and toolchain locking. The lock remains
	// held until Download/Unpack's deferred stage cleanup has run.
	acquisition, err := localruntime.AcquireLifecycleLock(context.Background(), paths.AcquisitionLock)
	if err != nil {
		return fmt.Errorf("acquire project acquisition lock: %w", err)
	}
	defer acquisition.Release()
	removed, err := packageacquire.CleanupStages(filepath.Join(selected.Root, ".teamup"))
	if err != nil {
		return fmt.Errorf("inspect abandoned package stages: %w", err)
	}
	if len(removed) != 0 {
		_, _ = fmt.Fprintf(os.Stderr, "Removed %d abandoned package acquisition stage(s).\n", len(removed))
	}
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
	if info.IsDir() {
		if len(args) == 3 {
			return usageError("--sha256 applies to archive/download bytes, not an unpacked plugin directory")
		}
		return installPlugin(selected, absolute, plugininstall.Source{Kind: "local", Reference: absolute}, "", "")
	}
	if strings.HasSuffix(source, ".tar.gz") {
		return installArchive(selected, absolute, plugininstall.Source{Kind: "local", Reference: absolute}, optionalSHA(args), "", "")
	}
	return coreinstall.Install(coreinstall.Options{ProjectRoot: selected.Root, BinaryPath: absolute,
		ExpectedSHA256: optionalSHA(args), SourceKind: "file", SourceRef: absolute, CallerDir: selected.Root})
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
	return installArchive(selected, path, plugininstall.Source{Kind: "url", Reference: source, ArchiveSHA256: digest}, digest, "", "")
}

func installRelease(selected project.Project, name, version string) error {
	if name == "" || version == "" {
		return usageError("usage: teamup install PACKAGE@VERSION")
	}
	release, err := packageacquire.ResolveRelease(context.Background(), nil, os.Getenv("TEAMUP_RELEASE_API_BASE"), name, version)
	if err != nil {
		return err
	}
	expected, err := packageacquire.ReleaseChecksum(context.Background(), nil, release.ChecksumURL, release.ArchiveName)
	if err != nil {
		return err
	}
	path, digest, cleanup, err := packageacquire.Download(context.Background(), nil, release.ArchiveURL,
		filepath.Join(selected.Root, ".teamup"), expected)
	defer cleanup()
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stdout, "Resolved %s@%s; verified published SHA-256 %s.\n", name, release.Version, digest)
	return installArchive(selected, path, plugininstall.Source{Kind: "release", Reference: name + "@" + version, ArchiveSHA256: digest}, digest, release.Version, name)
}

func installArchive(selected project.Project, archive string, source plugininstall.Source, expected, version, packageName string) error {
	kind, artifact, digest, cleanup, err := packageacquire.Unpack(archive, filepath.Join(selected.Root, ".teamup"))
	defer cleanup()
	if err != nil {
		return err
	}
	if expected != "" && digest != expected {
		return errors.New("package archive SHA-256 does not match expected digest")
	}
	if kind == "plugin" {
		if packageName == "core" {
			return errors.New("core release asset contains a plugin bundle")
		}
		return installPlugin(selected, artifact, source, version, packageName)
	}
	if packageName != "" && packageName != "core" {
		return errors.New("plugin release asset contains a core executable")
	}
	identity, err := management.Probe(artifact)
	if err != nil {
		return err
	}
	if version != "" && identity.Version != version {
		return errors.New("core archive version does not match selected release")
	}
	archiveSHA := ""
	if source.Kind != "local" {
		archiveSHA = digest
	}
	return coreinstall.Install(coreinstall.Options{ProjectRoot: selected.Root, BinaryPath: artifact,
		SourceKind: source.Kind, SourceRef: source.Reference, ArchiveSHA256: archiveSHA, CallerDir: selected.Root})
}

func installPlugin(selected project.Project, bundle string, source plugininstall.Source, version, packageName string) error {
	path := corePath(selected.Root)
	if err := toolchain.VerifyCore(selected.Root, path); err != nil {
		return fmt.Errorf("install a project core before a plugin: %w", err)
	}
	coreInfo, err := management.Probe(path)
	if err != nil {
		return err
	}
	manifest, err := plugins.LoadManifest(filepath.Join(bundle, "manifest.json"))
	if err != nil {
		return err
	}
	if coreInfo.PluginProtocol < manifest.Protocol.Min || coreInfo.PluginProtocol > manifest.Protocol.Max {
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
	result, err := plugininstall.InstallBundle(context.Background(), selected.Root, bundle, source)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(os.Stdout, "Selected plugin %s %s (%s); enablement and running services are unchanged. Runtime state was not checked; run 'teamup plugin status %s' to inspect the current pin, process, and restart need.\n", result.PluginID, result.Version, result.Digest, result.PluginID)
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

// Before a core is installed, only the two structural bootstrap files may
// exist. Complete project destruction is delegated to the selected core.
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
			return usageError("usage: teamup destroy [--dry-run|--yes]")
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
		return dispatch(append([]string{"destroy"}, args...))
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
