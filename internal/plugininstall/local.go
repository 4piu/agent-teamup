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
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const (
	maxBundleFiles = 256
	maxBundleBytes = 128 << 20
)

// Result describes the exact project selection made by InstallLocal.
type Result struct {
	PluginID      string
	Version       string
	ManifestPath  string
	Digest        string
	Revision      int64
	Changed       bool
	FirstInstall  bool
	DisplayName   string
	ComponentKind plugins.ComponentKind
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
	return installBundle(ctx, projectRoot, bundlePath, sourceInfo, false, false, nil)
}

// InstallBundleLocked publishes and selects a bundle while the caller owns
// the project's lifecycle lock. Acquisition must precede that lock.
func InstallBundleLocked(ctx context.Context, root, bundle string, source Source) (Result, error) {
	return installBundle(ctx, root, bundle, source, true, false, nil)
}

// InstallBundleForStoppedRoomLocked selects the bundle and records a first
// install's pending enablement in the same commit. The caller holds the
// lifecycle lock and has confirmed that the room is stopped.
func InstallBundleForStoppedRoomLocked(ctx context.Context, root, bundle string, source Source) (Result, error) {
	return installBundle(ctx, root, bundle, source, true, true, nil)
}

// PublishBundleLocked publishes a bundle and updates only the caller's pending
// document. The caller commits that complete document once after all parts.
func PublishBundleLocked(ctx context.Context, projectRoot, bundlePath string, sourceInfo Source, pendingEnable bool, document *toolchain.Document) (Result, error) {
	if document == nil {
		return Result{}, errors.New("nil deferred toolchain document")
	}
	return installBundle(ctx, projectRoot, bundlePath, sourceInfo, true, pendingEnable, document)
}

func installBundle(ctx context.Context, projectRoot, bundlePath string, sourceInfo Source, lifecycleLockHeld, pendingEnable bool, deferred *toolchain.Document) (Result, error) {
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
	paths, err := localruntime.ResolvePathsForLock(projectRoot, binding.ProjectID)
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
	source, err := filepath.Abs(bundlePath)
	if err != nil {
		return Result{}, err
	}
	pluginsRoot := filepath.Join(projectRoot, ".teamup", "programs", "plugins")
	source, err = resolveSourceRoot(filepath.Clean(source), pluginsRoot)
	if err != nil {
		return Result{}, err
	}
	manifest, err := CheckBundle(ctx, source)
	if err != nil {
		return Result{}, err
	}
	if err := CheckSettingsFileNames(selection.Plugins, manifest.PluginID); err != nil {
		return Result{}, err
	}
	if err := localruntime.PreparePathsAfterLock(paths); err != nil {
		return Result{}, err
	}
	executableRel, _ := filepath.Rel(source, manifest.Entrypoint.Executable)
	if rel, err := filepath.Rel(source, pluginsRoot); err == nil && (rel == "." || safeRelative(rel)) {
		return Result{}, errors.New("plugin bundle cannot contain the project plugin store")
	}
	if err := project.MakePrivateDirectoryIfAbsent(filepath.Dir(pluginsRoot)); err != nil {
		return Result{}, err
	}
	if err := project.MakePrivateDirectoryIfAbsent(pluginsRoot); err != nil {
		return Result{}, err
	}
	digest, err := toolchain.BundleDigestForInstall(source, executableRel)
	if err != nil {
		return Result{}, err
	}
	manifestSHA, err := toolchain.SHA256RegularFile(filepath.Join(source, "manifest.json"), maxBundleBytes)
	if err != nil {
		return Result{}, err
	}
	executableSHA, err := toolchain.SHA256RegularFile(filepath.Join(source, executableRel), maxBundleBytes)
	if err != nil {
		return Result{}, err
	}
	receipt, err := receiptFromBundle(source, true, manifest.PluginID, manifest.PluginVersion, digest, manifestSHA, executableRel, executableSHA)
	if err != nil {
		return Result{}, err
	}
	// The source entrypoint passed the access check. Record the marker that
	// copyBundle will publish so the staged receipt can verify it.
	entrypoint := receipt.Files[executableRel]
	entrypoint.Executable = true
	receipt.Files[executableRel] = entrypoint
	// Re-read identity after hashing the complete source. A source that changes
	// during acquisition is rejected again after the recorded copy is made.
	validatedManifest, err := plugins.LoadBundleManifest(source)
	if err != nil || validatedManifest.PluginID != manifest.PluginID || validatedManifest.PluginVersion != manifest.PluginVersion ||
		validatedManifest.Entrypoint.Executable != filepath.Join(source, executableRel) {
		return Result{}, &ContentError{Cause: errors.New("plugin source identity changed while it was inspected")}
	}
	finalDir := filepath.Join(pluginsRoot, manifest.PluginID, manifest.PluginVersion, digest)
	ledgerKey := bundleKey(receipt)
	manifestRel := filepath.ToSlash(filepath.Join(".teamup", "programs", "plugins", manifest.PluginID, manifest.PluginVersion, digest, "manifest.json"))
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
	result := Result{PluginID: manifest.PluginID, Version: manifest.PluginVersion, ManifestPath: filepath.Join(finalDir, "manifest.json"), Digest: digest, DisplayName: manifest.DisplayName, ComponentKind: manifest.ComponentKind}
	apply := func(document *toolchain.Document) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := CheckSettingsFileNames(document.Plugins, manifest.PluginID); err != nil {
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
		result.FirstInstall = !selected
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
		if err := project.MakePrivateDirectoryIfAbsent(idDir); err != nil {
			return err
		}
		if err := project.MakePrivateDirectoryIfAbsent(versionDir); err != nil {
			return err
		}
		if err := syncDirectory(idDir); err != nil {
			return err
		}
		if err := syncDirectory(pluginsRoot); err != nil {
			return err
		}
		_, existsErr := os.Lstat(finalDir)
		repair := false
		if existsErr == nil {
			// A copy that no longer matches its digest is the package's own
			// files gone wrong; installing the same version again puts them
			// back instead of refusing.
			repair = verifyExistingBundle(finalDir, digest, manifestSHA, executableRel, executableSHA) != nil
		} else if !errors.Is(existsErr, os.ErrNotExist) {
			return existsErr
		}
		if repair || existsErr != nil {
			stage := bundleStagePath(projectRoot, receipt)
			if err := project.CreatePrivateDirectory(stage); err != nil {
				return err
			}
			if err := copyBundle(ctx, source, stage, executableRel); err != nil {
				return err
			}
			copied, err := receiptFromBundle(stage, false, receipt.PluginID, receipt.Version, receipt.Digest,
				receipt.ManifestSHA256, receipt.Executable, receipt.ExecutableSHA256)
			if err != nil || !reflect.DeepEqual(copied, receipt) {
				return &ContentError{Cause: errors.New("plugin source changed while it was copied")}
			}
			if err := makeReadOnly(stage); err != nil {
				return err
			}
			if err := verifyExistingBundle(stage, digest, manifestSHA, executableRel, executableSHA); err != nil {
				return fmt.Errorf("verify copied plugin bundle: %w", err)
			}
			// Check the copied content too. The source can change between the
			// initial content check and the receipt's first reads.
			if _, err := CheckBundle(ctx, stage); err != nil {
				return err
			}
			if repair {
				// The replacement is complete and verified; only now is the
				// old copy removed, and the verified stage takes its place.
				// If this is interrupted, the bundle is missing and the
				// verified stage is recorded, which the next install settles
				// like any interrupted publication.
				if err := removeBundle(finalDir); err != nil {
					return fmt.Errorf("restore the plugin files: %w", err)
				}
			}
			if err := localruntime.RenameExclusive(stage, finalDir); err != nil {
				return err
			}
			if err := syncDirectory(filepath.Dir(finalDir)); err != nil {
				return err
			}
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
		next.PendingEnable = manifest.ComponentKind != plugins.ComponentClient &&
			(current.PendingEnable || !selected && pendingEnable)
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

// validateBundleSource applies the same link, type, depth, and size
// bounds as the copier without creating any project-local artifact. The exact
// hashes are recorded only after this succeeds, and the copied tree is then
// compared with that receipt to close source-mutation races.
func validateBundleSource(ctx context.Context, source string) error {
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
			return project.CheckDirectory(path)
		}
		if rel == ledgerName {
			return errors.New("local plugin bundle contains reserved ownership filename")
		}
		if entry.IsDir() {
			directories++
			if directories > maxBundleFiles || strings.Count(rel, string(filepath.Separator)) >= 16 {
				return errors.New("local plugin bundle exceeds directory-count or depth limit")
			}
			return nil
		}
		info, err := sourceMemberInfo(path, entry, rel)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%q in the plugin folder isn't a regular file; replace the link or folder with the file itself", rel)
		}
		files++
		total += info.Size()
		if files > maxBundleFiles || total > maxBundleBytes {
			return errors.New("local plugin bundle exceeds size or file-count limit")
		}
		return nil
	})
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
			return project.CheckDirectory(path)
		}
		if rel == ledgerName {
			return errors.New("local plugin bundle contains reserved ownership filename")
		}
		target := filepath.Join(stage, rel)
		if entry.IsDir() {
			directories++
			if directories > maxBundleFiles || strings.Count(rel, string(filepath.Separator)) >= 16 {
				return errors.New("local plugin bundle exceeds directory-count or depth limit")
			}
			return os.Mkdir(target, 0o700)
		}
		// The file is opened without waiting for a writer, and its type and
		// size are read from the handle that is copied. A link the person
		// made is the file it leads to.
		input, info, err := openRegularFile(path)
		if err != nil {
			return fmt.Errorf("%q in the plugin folder isn't a regular file; replace the link or folder with the file itself", rel)
		}
		defer input.Close()
		files++
		total += info.Size()
		if files > maxBundleFiles || total > maxBundleBytes {
			return errors.New("local plugin bundle exceeds size or file-count limit")
		}
		if sourceCopyObserver != nil {
			sourceCopyObserver(rel)
		}
		mode := os.FileMode(0o600)
		if rel == executableRel || bundleExecutable(path, info) {
			mode = 0o700
		}
		output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		_, copyErr := io.CopyN(output, input, info.Size())
		if copyErr == nil {
			copyErr = output.Sync()
		}
		return errors.Join(copyErr, output.Close())
	})
}

func bundleDigest(root string) (string, error) {
	return toolchain.BundleDigest(root)
}

// removeBundle deletes a published bundle without changing the permissions of
// its files, which may be linked from outside the bundle.
func removeBundle(root string) error {
	if err := removeBundleFiles(root); err != nil {
		return err
	}
	return os.RemoveAll(root)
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
		if bundleExecutable(path, info) {
			mode = 0o500
		}
		return sealBundleFile(path, mode)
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

func verifyExistingBundle(path, digest, manifestSHA, executableRel, executableSHA string) error {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if err := checkInstalledDirectory(path); err != nil {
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
			return nil
		}
		if err := checkBundleRegular(member); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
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
		if err := checkBundleRegular(filepath.Join(path, filename)); err != nil {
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

func checkInstalledDirectory(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("plugin path %s must be a directory", path)
	}
	return nil
}

// sourceCopyObserver, when set by a test, hears of each file just before its
// bytes are copied.
var sourceCopyObserver func(rel string)

// sourceMemberInfo describes a member of a plugin folder the person chose. A
// link the person made is the regular file it leads to; a link that leads
// nowhere, loops, or leads to anything else is refused in plain words.
func sourceMemberInfo(path string, entry os.DirEntry, rel string) (os.FileInfo, error) {
	info, err := entry.Info()
	if err != nil {
		return nil, err
	}
	if entry.Type()&os.ModeSymlink == 0 {
		return info, nil
	}
	followed, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%q in the plugin folder is a link that leads nowhere; repair or remove it", rel)
	}
	if !followed.Mode().IsRegular() {
		return nil, fmt.Errorf("%q in the plugin folder links to something other than a file; replace the link with the file itself", rel)
	}
	return followed, nil
}

// resolveSourceRoot follows a link to the plugin folder itself, once, and
// refuses a folder that holds the project's own plugin store.
func resolveSourceRoot(bundlePath, pluginsRoot string) (string, error) {
	resolved, err := filepath.EvalSymlinks(bundlePath)
	if err != nil {
		return "", fmt.Errorf("%s leads nowhere; check the path or the link", bundlePath)
	}
	if rel, err := filepath.Rel(resolved, pluginsRoot); err == nil && (rel == "." || safeRelative(rel)) {
		return "", errors.New("plugin bundle cannot contain the project plugin store")
	}
	return resolved, nil
}
