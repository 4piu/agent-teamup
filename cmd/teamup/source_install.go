package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/configprovider"
	"github.com/4piu/agent-teamup/internal/coreinstall"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	pluginmanifest "github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

type sourceIdentity struct {
	path, commit string
	dirty        bool
}

func inspectSource(input string) (sourceIdentity, error) {
	if strings.HasPrefix(input, "git:") || strings.HasPrefix(input, "release:") {
		return sourceIdentity{}, errors.New("This source isn't supported yet. Use --from <folder>.")
	}
	abs, err := filepath.Abs(input)
	if err != nil {
		return sourceIdentity{}, err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return sourceIdentity{}, fmt.Errorf("%s isn't a Teamup source folder.", input)
	}
	if st, e := os.Stat(filepath.Join(abs, "cmd", "teamup")); e != nil || !st.IsDir() {
		return sourceIdentity{}, fmt.Errorf("%s isn't a Teamup source folder.", input)
	}
	commit, err := exec.Command("git", "-C", abs, "rev-parse", "HEAD").Output()
	if err != nil {
		return sourceIdentity{}, errors.New("--from needs a git checkout of Teamup.")
	}
	status, err := exec.Command("git", "-C", abs, "status", "--porcelain", "--untracked-files=normal").Output()
	if err != nil {
		return sourceIdentity{}, errors.New("--from needs a git checkout of Teamup.")
	}
	return sourceIdentity{path: abs, commit: strings.TrimSpace(string(commit)), dirty: len(status) != 0}, nil
}

func requireTool(name string) error {
	if _, err := exec.LookPath(name); err != nil {
		return fmt.Errorf("Building from source needs %s. Install it and try again.", name)
	}
	return nil
}

func runSelfUpdate(args []string) error {
	if len(args) != 2 || args[0] != "--from" {
		return usageError("usage: teamup self-update --from <checkout>")
	}
	removeOldLauncher()
	if err := requireTool("go"); err != nil {
		return err
	}
	source, err := inspectSource(args[1])
	if err != nil {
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
	name := tmp.Name()
	if err := tmp.Close(); err != nil {
		return err
	}
	defer os.Remove(name)
	cmd := exec.Command("go", "build", "-o", name, "./cmd/teamup")
	commandBuildEnvironment(cmd)
	cmd.Dir = source.path
	if out, err := cmd.CombinedOutput(); err != nil {
		return buildError("entry", out, err)
	}
	if err := os.Chmod(name, 0o755); err != nil {
		return err
	}
	if err := checkBuiltLauncher(name); err != nil {
		return err
	}
	if err := publishLauncher(name, target); err != nil {
		return err
	}
	if !pathContains(filepath.Dir(target)) {
		_, _ = fmt.Fprintln(os.Stdout, launcherPathHint(target))
	}
	return nil
}

// checkBuiltLauncher refuses a build that doesn't run as the teamup launcher,
// so a broken build never replaces the working one.
func checkBuiltLauncher(path string) error {
	broken := errors.New("self-update: the built launcher doesn't run.")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "version", "--json").Output()
	if err != nil {
		return broken
	}
	var info struct {
		Manager struct {
			Name string `json:"name"`
		} `json:"manager"`
	}
	if json.Unmarshal(out, &info) != nil || info.Manager.Name != "teamup" {
		return broken
	}
	return nil
}

func pathContains(dir string) bool {
	for _, item := range filepath.SplitList(os.Getenv("PATH")) {
		if same, _ := filepath.Abs(item); same == dir {
			return true
		}
	}
	return false
}

type fromOptions struct {
	source  string
	core    bool
	plugins []string
}

func parseFrom(args []string) (fromOptions, bool, error) {
	var o fromOptions
	found := false
	for _, arg := range args {
		if arg == "--from" {
			found = true
			break
		}
	}
	if !found {
		return o, false, nil
	}
	found = false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--from":
			if found || i+1 == len(args) {
				return o, true, usageError("usage: teamup install --from <dir> [--core] [--plugin <name>]")
			}
			found = true
			i++
			o.source = args[i]
		case "--core":
			o.core = true
		case "--plugin":
			if i+1 == len(args) {
				return o, found, usageError("--plugin needs a name")
			}
			i++
			o.plugins = append(o.plugins, args[i])
		default:
			return o, found, usageError("usage: teamup install --from <dir> [--core] [--plugin <name>]")
		}
	}
	return o, found, nil
}

func installFrom(selected project.Project, o fromOptions) error {
	if err := requireTool("go"); err != nil {
		return err
	}
	source, err := inspectSource(o.source)
	if err != nil {
		return err
	}
	plugins := append([]string(nil), o.plugins...)
	if !o.core && len(plugins) == 0 {
		o.core = true
		if doc, e := toolchain.Read(selected.Root); e == nil {
			for id := range doc.Plugins {
				plugins = append(plugins, strings.TrimPrefix(id, "teamup."))
			}
		}
	}
	for _, p := range plugins {
		if p != "session-manager" && p != "webui" {
			return fmt.Errorf("Unknown plugin %s.", p)
		}
		if p == "webui" {
			if err := requireTool("npm"); err != nil {
				return err
			}
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stage, cleanup, err := stageSource(ctx, source.path)
	if err != nil {
		return err
	}
	defer cleanup()
	buildRoot := filepath.Join(stage, ".teamup-build")
	if err := os.MkdirAll(buildRoot, 0o700); err != nil {
		return err
	}
	var core string
	if o.core {
		core = filepath.Join(buildRoot, toolchain.ProgramName("teamup-core"))
		if err := runBuild(ctx, stage, "core", []string{"go", "build", "-o", core, "./cmd/teamup-core"}); err != nil {
			return err
		}
	}
	bundles := map[string]string{}
	manifests := map[string]pluginmanifest.Manifest{}
	var pluginIDs []string
	for _, p := range plugins {
		b, err := buildPlugin(ctx, stage, buildRoot, p)
		if err != nil {
			return err
		}
		manifest, err := pluginmanifest.LoadManifest(filepath.Join(b, "manifest.json"))
		if err != nil {
			return err
		}
		pluginIDs = append(pluginIDs, manifest.PluginID)
		bundles[p] = b
		manifests[p] = manifest
	}
	dirty := source.dirty
	paths, err := localruntime.ResolvePathsForLock(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		return err
	}
	lockCtx, cancelLock := context.WithTimeout(ctx, 15*time.Second)
	defer cancelLock()
	lifecycle, err := localruntime.AcquireLifecycleLock(lockCtx, paths.LifecycleLock)
	if err != nil {
		return err
	}
	defer lifecycle.Release()
	pending, err := toolchain.Read(selected.Root)
	if errors.Is(err, os.ErrNotExist) {
		pending = toolchain.Document{FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform, Plugins: map[string]toolchain.Plugin{}, PluginRevisions: map[string]int64{}}
	} else if err != nil {
		return err
	}
	var socketPath string
	for _, manifest := range manifests {
		if _, installed := pending.Plugins[manifest.PluginID]; installed || manifest.ComponentKind == pluginmanifest.ComponentClient {
			continue
		}
		socketPath, err = firstInstallSocket(ctx, selected.Root)
		if err != nil {
			return err
		}
		break
	}
	if err := plugininstall.CheckSettingsFileNames(pending.Plugins, pluginIDs...); err != nil {
		return err
	}
	if err := localruntime.PreparePathsAfterLock(paths); err != nil {
		return err
	}
	backup, err := makeTransactionBackup(selected.Root, filepath.Join(buildRoot, "rollback"), pluginIDs)
	if err != nil {
		return err
	}
	rollback := func(cause error) error {
		restoreErr := backup.restore(selected.Root)
		coreErr := coreinstall.RollbackTransaction(selected.Root)
		if restoreErr != nil || coreErr != nil {
			return fmt.Errorf("%v (rollback: restore=%v core=%v)", cause, restoreErr, coreErr)
		}
		return cause
	}
	if o.core {
		identity, err := toolchain.ProbeCore(core)
		if err != nil {
			return err
		}
		digest, err := toolchain.SHA256File(core)
		if err != nil {
			return err
		}
		pending.Core = toolchain.Core{Source: "dir", SourceRef: source.path, Origin: toolchain.Origin{Kind: "dir", Path: source.path, Commit: &source.commit, Dirty: &dirty}, Version: identity.Version, Commit: identity.Commit, BuildTime: identity.BuildTime, ExecutableSHA256: digest}
	}
	pluginResults := make(map[string]plugininstall.Result, len(plugins))
	for _, p := range plugins {
		result, err := plugininstall.PublishBundleLocked(ctx, selected.Root, bundles[p], plugininstall.Source{Kind: "dir", Reference: source.path, Commit: source.commit, Dirty: &dirty}, socketPath == "", &pending)
		if err != nil {
			return rollback(err)
		}
		pluginResults[p] = result
	}
	if testFailure("after_plugins_published") {
		return rollback(errors.New("injected install failure at after_plugins_published"))
	}
	var activation coreinstall.Activation
	if o.core {
		if err := coreinstall.Install(coreinstall.Options{ProjectRoot: selected.Root, BinaryPath: core, SourceKind: "dir", SourceRef: source.path, SourceCommit: source.commit, SourceDirty: &dirty, CallerDir: selected.Root, LifecycleLockHeld: true, DeferredDocument: &pending, Activation: &activation}); err != nil {
			return rollback(err)
		}
		if testFailure("core_activate") {
			return rollback(errors.New("injected install failure at core_activate"))
		}
	}
	if err := toolchain.Commit(selected.Root, pending); err != nil {
		return rollback(err)
	}
	if testFailure("record_write") {
		return rollback(errors.New("injected install failure at record_write"))
	}
	if o.core {
		if err := coreinstall.FinishTransaction(selected.Root); err != nil {
			return rollback(err)
		}
	}
	plugininstall.MaintainLocked(ctx, selected.Root, os.Stderr)
	out := os.Stdout
	if o.core {
		coreinstall.ReportInstalled(out, selected.Root, activation)
		fmt.Fprintf(out, "Installed core from %s at %.12s%s.\n", source.path, source.commit, dirtySuffix(source.dirty))
	}
	for _, p := range plugins {
		fmt.Fprintf(out, "Installed %s from %s at %.12s%s.\n", p, source.path, source.commit, dirtySuffix(source.dirty))
		result := pluginResults[p]
		if result.FirstInstall && result.ComponentKind != pluginmanifest.ComponentClient {
			reportInstallEnablement(out, result.DisplayName, enableInstalledPlugin(ctx, result.PluginID, socketPath))
		}
	}
	return nil
}

func testFailure(point string) bool {
	return os.Getenv("TEAMUP_ENABLE_TEST_COMMANDS") != "" && os.Getenv("TEAMUP_TEST_FAIL_AT") == point
}

type transactionBackup struct {
	root    string
	entries map[string]bool
	// paths includes absent files so rollback removes files the install added.
	paths []string
	// pluginStore lists the plugin program directories (id, id/version and
	// id/version/digest, relative to .teamup/programs/plugins) that existed
	// before the transaction, and whether the store itself existed. Published
	// bundles are content-addressed, so rollback removes exactly the ones the
	// transaction added and leaves every earlier install in place.
	pluginStore       map[string]bool
	pluginStoreExists bool
}

func pluginStoreRoot(projectRoot string) string {
	return filepath.Join(projectRoot, ".teamup", "programs", "plugins")
}

// listPluginStore returns the id, id/version and id/version/digest directories.
func listPluginStore(projectRoot string) (map[string]bool, bool, error) {
	root := pluginStoreRoot(projectRoot)
	found := map[string]bool{}
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return found, false, nil
	} else if err != nil {
		return nil, false, err
	}
	if err := walkPluginLevel(root, "", 1, found); err != nil {
		return nil, false, err
	}
	return found, true, nil
}

func walkPluginLevel(root, rel string, depth int, found map[string]bool) error {
	entries, err := os.ReadDir(filepath.Join(root, rel))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		child := filepath.Join(rel, entry.Name())
		found[child] = true
		if depth < 3 {
			if err := walkPluginLevel(root, child, depth+1, found); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeAddedPlugins removes the plugin program directories the transaction
// created: the topmost directory that was not there before.
func (b transactionBackup) removeAddedPlugins(projectRoot string) error {
	root := pluginStoreRoot(projectRoot)
	if !b.pluginStoreExists {
		return os.RemoveAll(root)
	}
	after, exists, err := listPluginStore(projectRoot)
	if err != nil || !exists {
		return err
	}
	for rel := range after {
		if b.pluginStore[rel] {
			continue
		}
		parent := filepath.Dir(rel)
		if parent != "." && !b.pluginStore[parent] {
			continue // a deeper directory of an added one; removed with it
		}
		if err := os.RemoveAll(filepath.Join(root, rel)); err != nil {
			return err
		}
	}
	return nil
}

func makeTransactionBackup(projectRoot, backupRoot string, pluginIDs []string) (transactionBackup, error) {
	b := transactionBackup{root: backupRoot, entries: map[string]bool{}, paths: []string{"toolchain.json", "plugin-bundles.json"}}
	seen := map[string]bool{}
	for _, id := range pluginIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		b.paths = append(b.paths, filepath.Join("config", configprovider.PluginFile(id)))
	}
	if err := os.MkdirAll(backupRoot, 0o700); err != nil {
		return b, err
	}
	store, exists, err := listPluginStore(projectRoot)
	if err != nil {
		return b, err
	}
	b.pluginStore, b.pluginStoreExists = store, exists
	for _, rel := range b.paths {
		src := filepath.Join(projectRoot, ".teamup", rel)
		info, err := os.Lstat(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return b, err
		}
		b.entries[rel] = info.IsDir()
		dst := filepath.Join(backupRoot, rel)
		if info.IsDir() {
			if err := copyTree(src, dst); err != nil {
				return b, err
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return b, err
			}
			if err := copyFile(src, dst, info.Mode()); err != nil {
				return b, err
			}
		}
	}
	return b, nil
}

func (b transactionBackup) restore(projectRoot string) error {
	// Restore the recorded files first, then remove what the transaction added.
	// One failing part must not skip the others, so the errors are joined.
	var failures []error
	for _, rel := range b.paths {
		if err := b.restoreEntry(projectRoot, rel); err != nil {
			failures = append(failures, err)
		}
	}
	if err := b.removeAddedPlugins(projectRoot); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

func (b transactionBackup) restoreEntry(projectRoot, rel string) error {
	dst := filepath.Join(projectRoot, ".teamup", rel)
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	isDir, ok := b.entries[rel]
	if !ok {
		return nil
	}
	src := filepath.Join(b.root, rel)
	if isDir {
		return copyTree(src, dst)
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	return copyFile(src, dst, info.Mode())
}

func dirtySuffix(v bool) string {
	if v {
		return " (uncommitted changes)"
	}
	return ""
}

func stageSource(ctx context.Context, source string) (string, func(), error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", func() {}, err
	}
	root := filepath.Join(home, ".cache", "teamup", "build")
	if err := makeSourceBuildRoot(root); err != nil {
		return "", func() {}, err
	}
	dir, lock, err := claimRunFolder(root)
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() {
		_ = lock.Close()
		_ = os.RemoveAll(dir)
	}
	cmd := exec.Command("git", "-C", source, "ls-files", "-co", "--exclude-standard", "-z")
	out, err := cmd.Output()
	if err != nil {
		cleanup()
		return "", func() {}, err
	}
	for _, raw := range strings.Split(string(out), "\x00") {
		if raw == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			cleanup()
			return "", func() {}, err
		}
		src := filepath.Join(source, raw)
		dst := filepath.Join(dir, raw)
		info, err := os.Lstat(src)
		if err != nil {
			cleanup()
			return "", func() {}, err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			cleanup()
			return "", func() {}, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(src)
			if err != nil {
				cleanup()
				return "", func() {}, err
			}
			rel, err := filepath.Rel(source, target)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				cleanup()
				return "", func() {}, fmt.Errorf("The source has a symlink that points outside it: %s.", raw)
			}
			link, err := os.Readlink(src)
			if err == nil {
				err = os.Symlink(link, dst)
			}
			if err != nil {
				cleanup()
				return "", func() {}, err
			}
			continue
		}
		if info.IsDir() {
			continue
		}
		if err := copyFile(src, dst, info.Mode()); err != nil {
			cleanup()
			return "", func() {}, err
		}
	}
	return dir, cleanup, nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, e := os.Open(src)
	if e != nil {
		return e
	}
	defer in.Close()
	out, e := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
	if e != nil {
		return e
	}
	_, e = io.Copy(out, in)
	ce := out.Close()
	if e != nil {
		return e
	}
	return ce
}
func runBuild(ctx context.Context, dir, part string, args []string) error {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	commandBuildEnvironment(cmd)
	cmd.Dir = dir
	out, e := cmd.CombinedOutput()
	if e != nil {
		return buildError(part, out, e)
	}
	return nil
}
func buildError(part string, out []byte, cause error) error {
	lines := []string{}
	s := bufio.NewScanner(strings.NewReader(string(out)))
	for s.Scan() {
		lines = append(lines, s.Text())
	}
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return fmt.Errorf("build %s failed: %v\n%s", part, cause, strings.Join(lines, "\n"))
}
func buildPlugin(ctx context.Context, root, outRoot, name string) (string, error) {
	module := filepath.Join(root, "plugins", name)
	bundle := filepath.Join(outRoot, name)
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		return "", err
	}
	binary := "teamup-" + name
	program := toolchain.ProgramName(binary)
	for _, f := range []string{"manifest.json", "THIRD_PARTY_NOTICES.txt"} {
		source, destination := filepath.Join(module, f), filepath.Join(bundle, f)
		if st, err := os.Stat(source); err == nil {
			if f == "manifest.json" && program != binary {
				err = stageSourcePluginManifest(source, destination, binary, program, st.Mode())
			} else {
				err = copyFile(source, destination, st.Mode())
			}
			if err != nil {
				return "", err
			}
		}
	}
	if st, err := os.Stat(filepath.Join(root, "LICENSE")); err == nil {
		if err := copyFile(filepath.Join(root, "LICENSE"), filepath.Join(bundle, "LICENSE"), st.Mode()); err != nil {
			return "", err
		}
	}
	if st, err := os.Stat(filepath.Join(module, "schemas")); err == nil && st.IsDir() {
		if err := copyTree(filepath.Join(module, "schemas"), filepath.Join(bundle, "schemas")); err != nil {
			return "", err
		}
	}
	if st, err := os.Stat(filepath.Join(module, "config-defaults")); err == nil && st.IsDir() {
		if err := copyTree(filepath.Join(module, "config-defaults"), filepath.Join(bundle, "config-defaults")); err != nil {
			return "", err
		}
	}
	if name == "webui" {
		if err := runBuild(ctx, module, name, []string{"npm", "ci", "--ignore-scripts"}); err != nil {
			return "", err
		}
		if err := runBuild(ctx, module, name, []string{"npm", "run", "build"}); err != nil {
			return "", err
		}
	}
	if err := runBuild(ctx, module, name, []string{"go", "build", "-o", filepath.Join(bundle, program), "./cmd/" + binary}); err != nil {
		return "", err
	}
	return bundle, nil
}

func stageSourcePluginManifest(source, destination, binary, program string, mode os.FileMode) error {
	file, err := os.Open(source)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, pluginmanifest.MaxManifestBytes+1))
	if err != nil {
		return err
	}
	stamped, err := stampSourcePluginEntrypoint(data, binary, program)
	if err != nil {
		return fmt.Errorf("%w: plugin manifest %q: %w", pluginmanifest.ErrInvalidManifest, source, err)
	}
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode.Perm())
	if err != nil {
		return err
	}
	_, err = out.Write(stamped)
	return errors.Join(err, out.Close())
}

func stampSourcePluginEntrypoint(data []byte, binary, program string) ([]byte, error) {
	if len(data) > pluginmanifest.MaxManifestBytes {
		return nil, fmt.Errorf("plugin manifest exceeds %d bytes", pluginmanifest.MaxManifestBytes)
	}
	entrypoint, entrypointStart, err := sourcePluginManifestField(data, "entrypoint")
	if err != nil {
		return nil, err
	}
	executable, executableStart, err := sourcePluginManifestField(entrypoint, "executable")
	if err != nil {
		return nil, fmt.Errorf("entrypoint: %w", err)
	}
	var declared string
	if err := json.Unmarshal(executable, &declared); err != nil {
		return nil, fmt.Errorf("entrypoint.executable: %w", err)
	}
	if declared != binary {
		return nil, fmt.Errorf("entrypoint executable is %q, want %q", declared, binary)
	}

	// Keep the rest of the original document for strict manifest validation.
	// Re-encoding an object would erase duplicate fields before validation.
	start := entrypointStart + executableStart
	replacement, _ := json.Marshal(program)
	return slices.Concat(data[:start], replacement, data[start+len(executable):]), nil
}

func sourcePluginManifestField(data []byte, name string) (json.RawMessage, int, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return nil, 0, err
	}
	if token != json.Delim('{') {
		return nil, 0, errors.New("expected JSON object")
	}
	var field json.RawMessage
	var start int
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, 0, err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, 0, err
		}
		// The manifest loader's typed decoder also matches case variants.
		if !strings.EqualFold(key.(string), name) {
			continue
		}
		if key != name || field != nil {
			return nil, 0, fmt.Errorf("ambiguous field %q", name)
		}
		field = value
		start = int(decoder.InputOffset()) - len(value)
	}
	if field == nil {
		return nil, 0, fmt.Errorf("required field %q is missing", name)
	}
	return field, start, nil
}

func copyTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if err := os.MkdirAll(target, info.Mode().Perm()); err != nil {
				return err
			}
			return os.Chmod(target, info.Mode().Perm())
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return copyFile(path, target, info.Mode())
	})
}

var _ = time.Second

// afterRunFolderCreated is a test hook that runs between creating a run folder
// and locking it.
var afterRunFolderCreated func()

// claimRunFolder sweeps the run folders left by killed runs and creates this
// run's own folder with its lock held. The sweep and
// the claim happen together under one exclusive lock on the build root, so a
// sweep never sees a folder whose run has not locked it yet. The kernel
// releases the root lock if the holder dies.
func claimRunFolder(root string) (string, *os.File, error) {
	rootLock, err := os.OpenFile(filepath.Join(root, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return "", nil, err
	}
	defer rootLock.Close()
	if err := lockBuildFile(rootLock, false); err != nil {
		return "", nil, err
	}
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "run-") {
			continue
		}
		old := filepath.Join(root, entry.Name())
		lock, err := os.OpenFile(filepath.Join(old, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			continue
		}
		locked := lockBuildFile(lock, true) == nil
		// The root lock prevents another run from claiming the folder.
		// Close the file before removing it, which Windows requires.
		_ = lock.Close()
		if locked {
			_ = os.RemoveAll(old)
		}
	}
	dir, err := os.MkdirTemp(root, "run-")
	if err != nil {
		return "", nil, err
	}
	if afterRunFolderCreated != nil {
		afterRunFolderCreated()
	}
	lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	if err := lockBuildFile(lock, true); err != nil {
		_ = lock.Close()
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return dir, lock, nil
}
