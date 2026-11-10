// Package plugininstall acquires explicit plugin bundles for one project.
package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"golang.org/x/sys/unix"
)

const (
	maxBundleFiles = 256
	maxBundleBytes = 128 << 20
)

// Result describes the exact project selection made by InstallLocal.
type Result struct {
	PluginID     string
	Version      string
	ManifestPath string
	Digest       string
	Revision     int64
	Changed      bool
}

// Source identifies how an already validated bundle was acquired. Archive
// digests are recorded only for downloaded packages; the immutable bundle
// digest remains the local installed-artifact identity.
type Source struct {
	Kind          string
	Reference     string
	ArchiveSHA256 string
	Commit        string
	Dirty         *bool
}

// InstallLocal copies an explicit local bundle into an immutable project-owned
// directory and selects it. It does not execute or change enablement.
func InstallLocal(ctx context.Context, projectRoot, bundlePath string) (Result, error) {
	absolute, err := filepath.Abs(bundlePath)
	if err != nil {
		return Result{}, err
	}
	return InstallBundle(ctx, projectRoot, bundlePath, Source{Kind: "local", Reference: absolute})
}

// InstallBundle copies and selects a local or downloaded plugin bundle.
func InstallBundle(ctx context.Context, projectRoot, bundlePath string, sourceInfo Source) (Result, error) {
	return installBundle(ctx, projectRoot, bundlePath, sourceInfo, false, nil)
}

// InstallBundleLocked publishes and selects a bundle while the caller owns
// the project's lifecycle lock. Acquisition must precede that lock.
func InstallBundleLocked(ctx context.Context, root, bundle string, source Source) (Result, error) {
	return installBundle(ctx, root, bundle, source, true, nil)
}

// PublishBundleLocked publishes a bundle and updates only the caller's pending
// document. The caller commits that complete document once after all parts.
func PublishBundleLocked(ctx context.Context, projectRoot, bundlePath string, sourceInfo Source, document *toolchain.Document) (Result, error) {
	if document == nil {
		return Result{}, errors.New("nil deferred toolchain document")
	}
	return installBundle(ctx, projectRoot, bundlePath, sourceInfo, true, document)
}

func installBundle(ctx context.Context, projectRoot, bundlePath string, sourceInfo Source, lifecycleLockHeld bool, deferred *toolchain.Document) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if bundlePath == "" {
		return Result{}, errors.New("explicit local plugin bundle path is required")
	}
	binding, err := project.ReadBinding(filepath.Join(projectRoot, ".teamup", "project.json"))
	if err != nil {
		return Result{}, err
	}
	paths, err := localruntime.ResolvePaths(projectRoot, binding.ProjectID)
	if err != nil {
		return Result{}, err
	}
	if !lifecycleLockHeld {
		lockContext, cancelLock := context.WithTimeout(ctx, 15*time.Second)
		lock, err := localruntime.AcquireLifecycleLock(lockContext, paths.LifecycleLock)
		cancelLock()
		if err != nil {
			return Result{}, err
		}
		defer lock.Release()
	}
	var selection toolchain.Document
	if deferred != nil {
		selection = *deferred
		selection.Plugins = maps.Clone(deferred.Plugins)
		selection.PluginRevisions = maps.Clone(deferred.PluginRevisions)
	} else {
		selection, err = toolchain.Read(projectRoot)
		if err != nil {
			return Result{}, fmt.Errorf("read project toolchain: %w", err)
		}
	}
	if err := checkDirectory(filepath.Join(projectRoot, ".teamup")); err != nil {
		return Result{}, err
	}
	source, err := filepath.Abs(bundlePath)
	if err != nil {
		return Result{}, err
	}
	source = filepath.Clean(source)
	if err := checkDirectory(source); err != nil {
		return Result{}, fmt.Errorf("local plugin bundle: %w", err)
	}
	manifest, err := plugins.LoadManifest(filepath.Join(source, "manifest.json"))
	if err != nil {
		return Result{}, err
	}
	if !safePathPart(manifest.PluginVersion) {
		return Result{}, errors.New("plugin version is unsafe as a managed path component")
	}
	executableRel, err := filepath.Rel(source, manifest.Entrypoint.Executable)
	if err != nil || !safeRelative(executableRel) || executableRel == "manifest.json" {
		return Result{}, errors.New("plugin executable must be inside the local bundle")
	}
	pluginsRoot := filepath.Join(projectRoot, ".teamup", "programs", "plugins")
	if rel, err := filepath.Rel(source, pluginsRoot); err == nil && (rel == "." || safeRelative(rel)) {
		return Result{}, errors.New("plugin bundle cannot contain the project plugin store")
	}
	if err := validateBundleSource(ctx, source, executableRel); err != nil {
		return Result{}, err
	}
	if err := ensurePrivateDirectory(filepath.Dir(pluginsRoot)); err != nil {
		return Result{}, err
	}
	if err := ensurePrivateDirectory(pluginsRoot); err != nil {
		return Result{}, err
	}
	digest, err := toolchain.BundleDigest(source)
	if err != nil {
		return Result{}, err
	}
	manifestSHA, err := toolchain.SHA256File(filepath.Join(source, "manifest.json"))
	if err != nil {
		return Result{}, err
	}
	executableSHA, err := toolchain.SHA256File(filepath.Join(source, executableRel))
	if err != nil {
		return Result{}, err
	}
	receipt, err := receiptFromBundle(source, manifest.PluginID, manifest.PluginVersion, digest, manifestSHA, executableRel, executableSHA)
	if err != nil {
		return Result{}, err
	}
	// Re-read identity after hashing the complete source. A source that changes
	// during acquisition is rejected again after the recorded copy is made.
	validatedManifest, err := plugins.LoadManifest(filepath.Join(source, "manifest.json"))
	if err != nil || validatedManifest.PluginID != manifest.PluginID || validatedManifest.PluginVersion != manifest.PluginVersion ||
		validatedManifest.Entrypoint.Executable != filepath.Join(source, executableRel) {
		return Result{}, errors.New("plugin source identity changed while it was inspected")
	}
	finalDir := filepath.Join(pluginsRoot, manifest.PluginID, manifest.PluginVersion, digest)
	ledgerKey := bundleKey(receipt)
	manifestRel := filepath.Join(".teamup", "programs", "plugins", manifest.PluginID, manifest.PluginVersion, digest, "manifest.json")
	origin := toolchain.Origin{Kind: sourceInfo.Kind, Path: sourceInfo.Reference}
	if sourceInfo.Kind == "dir" {
		origin.Commit, origin.Dirty = &sourceInfo.Commit, sourceInfo.Dirty
	}
	next := toolchain.Plugin{Source: sourceInfo.Kind, SourceRef: sourceInfo.Reference, Origin: origin,
		ArchiveSHA256: sourceInfo.ArchiveSHA256, Version: manifest.PluginVersion, Manifest: manifestRel,
		ManifestSHA256: manifestSHA, ExecutableSHA256: executableSHA, BundleSHA256: digest}
	// Reject invalid source metadata before touching selection state.
	next.Revision = 1
	selection.Plugins[manifest.PluginID] = next
	selection.PluginRevisions[manifest.PluginID] = 1
	if err := selection.Validate(); err != nil {
		return Result{}, fmt.Errorf("invalid plugin artifact source: %w", err)
	}
	result := Result{PluginID: manifest.PluginID, Version: manifest.PluginVersion, ManifestPath: filepath.Join(finalDir, "manifest.json"), Digest: digest}
	apply := func(document *toolchain.Document) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ledger, _, err := readLedger(projectRoot)
		if err != nil {
			return err
		}
		if _, err := recoverOwnedStages(projectRoot, ledger); err != nil {
			return fmt.Errorf("recover interrupted plugin publication: %w", err)
		}
		if existing, ok := ledger.Bundles[ledgerKey]; ok && !reflect.DeepEqual(existing, receipt) {
			return errors.New("managed plugin bundle conflicts with ownership ledger")
		}
		current, selected := document.Plugins[manifest.PluginID]
		sameSelection := selected && sameArtifact(current, next)
		if !sameSelection && len(document.PluginRevisions) >= plugins.MaxRegistrations && document.PluginRevisions[manifest.PluginID] == 0 {
			return errors.New("project plugin revision history is full")
		}
		if !sameSelection && len(document.Plugins) >= plugins.MaxRegistrations && !selected {
			return errors.New("project plugin selections are full")
		}
		previous := document.PluginRevisions[manifest.PluginID]
		if !sameSelection && previous == int64(^uint64(0)>>1) {
			return errors.New("plugin revision exhausted")
		}
		ledgerChanged := false
		if _, recorded := ledger.Bundles[ledgerKey]; !recorded {
			ledger.Bundles[ledgerKey] = receipt
			ledgerChanged = true
		}
		// The exact receipt is durable before any bundle stage is created.
		if ledgerChanged {
			if err := writeLedger(projectRoot, ledger); err != nil {
				return err
			}
		}
		idDir := filepath.Dir(filepath.Dir(finalDir))
		versionDir := filepath.Dir(finalDir)
		if err := ensurePrivateDirectory(idDir); err != nil {
			return err
		}
		if err := ensurePrivateDirectory(versionDir); err != nil {
			return err
		}
		if err := syncDirectory(idDir); err != nil {
			return err
		}
		if err := syncDirectory(pluginsRoot); err != nil {
			return err
		}
		if _, err := os.Lstat(finalDir); errors.Is(err, os.ErrNotExist) {
			stage := bundleStagePath(projectRoot, receipt)
			if err := os.Mkdir(stage, 0o700); err != nil {
				return err
			}
			if err := copyBundle(ctx, source, stage, executableRel); err != nil {
				return err
			}
			copied, err := receiptFromBundle(stage, receipt.PluginID, receipt.Version, receipt.Digest,
				receipt.ManifestSHA256, receipt.Executable, receipt.ExecutableSHA256)
			if err != nil || !reflect.DeepEqual(copied, receipt) {
				return errors.New("plugin source changed while it was copied")
			}
			if err := makeReadOnly(stage); err != nil {
				return err
			}
			if err := verifyExistingBundle(stage, digest, manifestSHA, executableRel, executableSHA); err != nil {
				return fmt.Errorf("verify copied plugin bundle: %w", err)
			}
			if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, finalDir, unix.RENAME_NOREPLACE); err != nil {
				return err
			}
			if err := syncDirectory(filepath.Dir(finalDir)); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if err := verifyExistingBundle(finalDir, digest, manifestSHA, executableRel, executableSHA); err != nil {
			return err
		}
		if err := installConfigDefaults(ctx, projectRoot, finalDir, receipt); err != nil {
			return err
		}
		if sameSelection {
			result.Revision = current.Revision
			return nil
		}
		if document.Plugins == nil {
			document.Plugins = map[string]toolchain.Plugin{}
		}
		if document.PluginRevisions == nil {
			document.PluginRevisions = map[string]int64{}
		}
		next.Revision = previous + 1
		document.PluginRevisions[manifest.PluginID] = next.Revision
		document.Plugins[manifest.PluginID] = next
		result.Revision, result.Changed = next.Revision, true
		return nil
	}
	if deferred != nil {
		err = apply(deferred)
	} else {
		err = toolchain.Update(projectRoot, apply)
	}
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

func sameArtifact(current, next toolchain.Plugin) bool {
	return current.Source == next.Source && current.SourceRef == next.SourceRef && current.ArchiveSHA256 == next.ArchiveSHA256 &&
		current.Version == next.Version && current.Manifest == next.Manifest &&
		current.ManifestSHA256 == next.ManifestSHA256 && current.ExecutableSHA256 == next.ExecutableSHA256 &&
		current.BundleSHA256 == next.BundleSHA256
}

func safePathPart(value string) bool {
	if value == "" || value == "." || value == ".." || len(value) > plugins.MaxPluginVersionBytes {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' || r == '+') {
			return false
		}
	}
	return true
}

func safeRelative(value string) bool {
	return value != "" && value != "." && value != ".." && !filepath.IsAbs(value) &&
		filepath.Clean(value) == value && !strings.HasPrefix(value, ".."+string(filepath.Separator)) && !strings.Contains(value, "\\")
}

func checkDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("unsafe plugin directory %s", path)
	}
	return nil
}

func checkRegular(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
		return errors.New("file must be a regular, owned, non-publicly-writable file")
	}
	return nil
}

func ensurePrivateDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return checkDirectory(path)
}

// validateBundleSource applies the same ownership, link, mode, depth, and size
// bounds as the copier without creating any project-local artifact. The exact
// hashes are recorded only after this succeeds, and the copied tree is then
// compared with that receipt to close source-mutation races.
func validateBundleSource(ctx context.Context, source, executableRel string) error {
	files, directories, total := 0, 0, int64(0)
	err := filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return checkDirectory(path)
		}
		if rel == ledgerName {
			return errors.New("local plugin bundle contains reserved ownership filename")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("unsafe bundle member %q", rel)
		}
		if entry.IsDir() {
			directories++
			if directories > maxBundleFiles || strings.Count(rel, string(filepath.Separator)) >= 16 {
				return errors.New("local plugin bundle exceeds directory-count or depth limit")
			}
			if rel == defaultsDirectory && info.Mode().Perm() != 0o700 {
				return fmt.Errorf("plugin config default directory must be private: %s", rel)
			}
			return nil
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || stat.Nlink != 1 {
			return fmt.Errorf("bundle member %q must be a single-link regular file", rel)
		}
		files++
		total += info.Size()
		if files > maxBundleFiles || total > maxBundleBytes {
			return errors.New("local plugin bundle exceeds size or file-count limit")
		}
		if rel == executableRel && info.Mode().Perm()&0o100 == 0 {
			return errors.New("plugin executable is not executable")
		}
		return nil
	})
	if err != nil {
		return err
	}
	// The room must be able to load the defaults, so they are checked before
	// anything is created.
	if _, statErr := os.Lstat(filepath.Join(source, defaultsDirectory)); statErr == nil {
		return validateConfigDefaults(filepath.Join(source, defaultsDirectory))
	}
	return nil
}

func copyBundle(ctx context.Context, source, stage, executableRel string) error {
	files, directories, total := 0, 0, int64(0)
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return checkDirectory(path)
		}
		if rel == ledgerName {
			return errors.New("local plugin bundle contains reserved ownership filename")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("unsafe bundle member %q", rel)
		}
		target := filepath.Join(stage, rel)
		if entry.IsDir() {
			directories++
			if directories > maxBundleFiles || strings.Count(rel, string(filepath.Separator)) >= 16 {
				return errors.New("local plugin bundle exceeds directory-count or depth limit")
			}
			return os.Mkdir(target, 0o700)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || stat.Nlink != 1 {
			return fmt.Errorf("bundle member %q must be a single-link regular file", rel)
		}
		files++
		total += info.Size()
		if files > maxBundleFiles || total > maxBundleBytes {
			return errors.New("local plugin bundle exceeds size or file-count limit")
		}
		mode := os.FileMode(0o600)
		if rel == executableRel || info.Mode().Perm()&0o100 != 0 {
			mode = 0o700
		}
		input, err := os.Open(path)
		if err != nil {
			return err
		}
		output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			_ = input.Close()
			return err
		}
		_, copyErr := io.CopyN(output, input, info.Size())
		if copyErr == nil {
			copyErr = output.Sync()
		}
		closeErr := errors.Join(input.Close(), output.Close())
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func bundleDigest(root string) (string, error) {
	return toolchain.BundleDigest(root)
}

func makeReadOnly(root string) error {
	var directories []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			directories = append(directories, path)
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := os.FileMode(0o400)
		if info.Mode().Perm()&0o100 != 0 {
			mode = 0o500
		}
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		return errors.Join(file.Sync(), file.Close())
	})
	if err != nil {
		return err
	}
	for i := len(directories) - 1; i >= 0; i-- {
		if err := syncDirectory(directories[i]); err != nil {
			return err
		}
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

func verifyExistingBundle(path, digest, manifestSHA, executableRel, executableSHA string) error {
	if err := checkDirectory(path); err != nil {
		return err
	}
	files, directories, total := 0, 0, int64(0)
	if err := filepath.WalkDir(path, func(member string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			directories++
			if directories > maxBundleFiles || strings.Count(strings.TrimPrefix(member, path), string(filepath.Separator)) > 16 {
				return errors.New("existing managed plugin bundle exceeds directory limit")
			}
			return checkDirectory(member)
		}
		if err := checkRegular(member); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm() != 0o400 && info.Mode().Perm() != 0o500 {
			return fmt.Errorf("existing managed plugin file has changed mode: %s", member)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 {
			return errors.New("existing managed plugin file has multiple links")
		}
		files++
		total += info.Size()
		if files > maxBundleFiles || total > maxBundleBytes {
			return errors.New("existing managed plugin bundle exceeds size or file-count limit")
		}
		return nil
	}); err != nil {
		return err
	}
	actual, err := toolchain.BundleDigest(path)
	if err != nil || actual != digest {
		return errors.New("existing managed plugin bundle differs from its digest")
	}
	for filename, expected := range map[string]string{"manifest.json": manifestSHA, executableRel: executableSHA} {
		if err := checkRegular(filepath.Join(path, filename)); err != nil {
			return err
		}
		actual, err := toolchain.SHA256File(filepath.Join(path, filename))
		if err != nil || actual != expected {
			return errors.New("existing managed plugin file differs from its selection")
		}
	}
	_, err = plugins.LoadManifest(filepath.Join(path, "manifest.json"))
	return err
}
