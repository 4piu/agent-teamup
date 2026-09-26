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
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/coreinstall"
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
  enable     Enable a selected service or connector plugin.
  disable    Disable a selected service or connector plugin.
  configure  Guide first-party plugin settings in this project.
  destroy    Preview or remove Teamup project state.
  version    Show manager and selected core identity.
  licenses   Show manager third-party notices.
  help       Show this index or contextual command help.

Core commands (available after installing a core):
  server, chat, connector, plugin, worker, webui, service, diagnostics

Start with 'teamup init', then 'teamup install /path/to/teamup-core'.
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
  teamup install core@latest
  teamup install core@VERSION
  teamup install webui@VERSION
  teamup install <local-path>
  teamup install <https-url> [--sha256 DIGEST]

Install and pin one artifact in an initialized project. Local paths may name
a core executable, plugin bundle directory, or package archive. First-party
release checksums are fetched automatically. --sha256 is optional for an
explicit HTTPS URL; without it, the downloaded hash is pinned but the
publisher is not independently verified. Installing a plugin does not enable
or launch it.
`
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
	result := struct {
		SchemaVersion int             `json:"schema_version"`
		Manager       buildinfo.Info  `json:"manager"`
		Core          *buildinfo.Info `json:"core,omitempty"`
		Status        string          `json:"core_status"`
	}{SchemaVersion: 1, Manager: buildinfo.Current(), Status: "no_project"}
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
	return nil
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
	if len(args) != 1 && !(len(args) == 3 && args[1] == "--sha256") {
		return usageError("usage: teamup install SOURCE [--sha256 DIGEST]")
	}
	selected, err := currentProject()
	if err != nil {
		return fmt.Errorf("install requires an initialized project: %w", err)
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
		return installPlugin(selected, absolute, plugininstall.Source{Kind: "local"}, "", "")
	}
	if strings.HasSuffix(source, ".tar.gz") {
		return installArchive(selected, absolute, plugininstall.Source{Kind: "local"}, optionalSHA(args), "", "")
	}
	return coreinstall.Install(coreinstall.Options{ProjectRoot: selected.Root, BinaryPath: absolute,
		ExpectedSHA256: optionalSHA(args), SourceKind: "local", CallerDir: selected.Root})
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
	release, err := packageacquire.ResolveRelease(context.Background(), nil, "", name, version)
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
	return installArchive(selected, path, plugininstall.Source{Kind: "release", ArchiveSHA256: digest}, digest, release.Version, name)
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
	return withQuiescentProject(selected, func() error {
		result, err := plugininstall.InstallBundle(context.Background(), selected.Root, bundle,
			pluginReferenceCheck{path: path, root: selected.Root}, source)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(os.Stdout, "Installed plugin %s %s (%s); it is not enabled.\n", result.PluginID, result.Version, result.Digest)
		return nil
	})
}

type pluginReferenceCheck struct{ path, root string }

func (check pluginReferenceCheck) CheckPluginUnreferenced(ctx context.Context, id string) error {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	call := exec.CommandContext(bounded, check.path, "__management", "check-plugin-unreferenced", id)
	call.Dir = check.root
	output, err := call.CombinedOutput()
	if len(output) > 4096 {
		return errors.New("core plugin reference response exceeds size limit")
	}
	if err != nil {
		return fmt.Errorf("selected core refused plugin replacement: %s: %w", strings.TrimSpace(string(output)), err)
	}
	return nil
}

func withQuiescentProject(selected project.Project, action func() error) error {
	paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	lock, err := localruntime.AcquireLifecycleLock(ctx, paths.LifecycleLock)
	if err != nil {
		return err
	}
	defer lock.Release()
	descriptor, err := localruntime.ReadDescriptor(paths.DescriptorPath)
	if err == nil {
		if err := localruntime.ValidateLiveProcess(descriptor); err == nil {
			return errors.New("project server is active; stop it before installing")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot establish project quiescence: %w", err)
	}
	return action()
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
	state := filepath.Join(selected.Root, ".teamup")
	entries, err := os.ReadDir(state)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != "project.json" && entry.Name() != ".gitignore" {
			return fmt.Errorf("init-only destruction refused: unexpected project state %s", entry.Name())
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("init-only destruction refused: unsafe file %s", entry.Name())
		}
	}
	ignore := filepath.Join(state, ".gitignore")
	data, err := os.ReadFile(ignore)
	if err != nil || string(data) != "*\n" {
		return errors.New("init-only destruction refused: project ignore differs from Teamup default")
	}
	_, _ = fmt.Fprintf(os.Stdout, "Remove init-only Teamup state at %s (native conversations unaffected):\n", state)
	_, _ = fmt.Fprintf(os.Stdout, "  remove %s\n  remove %s\n  remove %s\n", filepath.Join(state, "project.json"), ignore, state)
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
	for _, path := range []string{filepath.Join(state, "project.json"), ignore, state} {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintln(os.Stdout, "Teamup project destroyed.")
	return nil
}
