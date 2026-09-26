// Package plugininstall acquires explicit plugin bundles for one project.
package plugininstall

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/toolchain"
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
}

// InstallLocal copies an explicit local bundle into an immutable project-owned
// directory and selects it. It does not execute or enable the plugin. A changed
// selection must be unreferenced according to references; callers should use
// the project's plugin reference checker.
func InstallLocal(ctx context.Context, projectRoot, bundlePath string, references plugins.ReferenceChecker) (Result, error) {
	return InstallBundle(ctx, projectRoot, bundlePath, references, Source{Kind: "local"})
}

// InstallBundle copies and selects a local or downloaded plugin bundle.
func InstallBundle(ctx context.Context, projectRoot, bundlePath string, references plugins.ReferenceChecker, sourceInfo Source) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if references == nil {
		return Result{}, errors.New("plugin reference checker is required")
	}
	if bundlePath == "" {
		return Result{}, errors.New("explicit local plugin bundle path is required")
	}
	selection, err := toolchain.Read(projectRoot)
	if err != nil {
		return Result{}, fmt.Errorf("read project toolchain: %w", err)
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
	pluginsRoot := filepath.Join(projectRoot, ".teamup", "plugins")
	if rel, err := filepath.Rel(source, pluginsRoot); err == nil && (rel == "." || safeRelative(rel)) {
		return Result{}, errors.New("plugin bundle cannot contain the project plugin store")
	}
	if err := ensurePrivateDirectory(pluginsRoot); err != nil {
		return Result{}, err
	}
	stage, err := os.MkdirTemp(pluginsRoot, ".install-")
	if err != nil {
		return Result{}, err
	}
	defer os.RemoveAll(stage)
	if err := copyBundle(ctx, source, stage, executableRel); err != nil {
		return Result{}, err
	}
	for _, name := range []string{"manifest.json", executableRel, "LICENSE", "THIRD_PARTY_NOTICES.txt"} {
		if err := checkRegular(filepath.Join(stage, name)); err != nil {
			return Result{}, fmt.Errorf("required plugin file %q: %w", name, err)
		}
	}
	stagedManifest, err := plugins.LoadManifest(filepath.Join(stage, "manifest.json"))
	if err != nil {
		return Result{}, fmt.Errorf("validate copied plugin manifest: %w", err)
	}
	if stagedManifest.PluginID != manifest.PluginID || stagedManifest.PluginVersion != manifest.PluginVersion ||
		stagedManifest.Entrypoint.Executable != filepath.Join(stage, executableRel) {
		return Result{}, errors.New("copied plugin identity or executable changed")
	}
	digest, err := bundleDigest(stage)
	if err != nil {
		return Result{}, err
	}
	manifestSHA, err := toolchain.SHA256File(filepath.Join(stage, "manifest.json"))
	if err != nil {
		return Result{}, err
	}
	executableSHA, err := toolchain.SHA256File(filepath.Join(stage, executableRel))
	if err != nil {
		return Result{}, err
	}
	receipt, err := receiptFromBundle(stage, manifest.PluginID, manifest.PluginVersion, digest, manifestSHA, executableRel, executableSHA)
	if err != nil {
		return Result{}, err
	}
	finalDir := filepath.Join(pluginsRoot, manifest.PluginID, manifest.PluginVersion, digest)
	ledgerKey := filepath.Join("plugins", manifest.PluginID, manifest.PluginVersion, digest)
	manifestRel := filepath.Join(".teamup", "plugins", manifest.PluginID, manifest.PluginVersion, digest, "manifest.json")
	next := toolchain.Plugin{Source: sourceInfo.Kind, SourceRef: sourceInfo.Reference,
		ArchiveSHA256: sourceInfo.ArchiveSHA256, Version: manifest.PluginVersion, Manifest: manifestRel,
		ManifestSHA256: manifestSHA, ExecutableSHA256: executableSHA}
	// Reject invalid source metadata before touching selection state.
	next.Revision = 1
	selection.Plugins[manifest.PluginID] = next
	selection.PluginRevisions[manifest.PluginID] = 1
	if err := selection.Validate(); err != nil {
		return Result{}, fmt.Errorf("invalid plugin artifact source: %w", err)
	}
	result := Result{PluginID: manifest.PluginID, Version: manifest.PluginVersion, ManifestPath: filepath.Join(finalDir, "manifest.json"), Digest: digest}
	var configRollback func() error
	err = toolchain.Update(projectRoot, func(document *toolchain.Document) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ledger, _, err := readLedger(projectRoot)
		if err != nil {
			return err
		}
		if existing, ok := ledger.Bundles[ledgerKey]; ok && !reflect.DeepEqual(existing, receipt) {
			return errors.New("managed plugin bundle conflicts with ownership ledger")
		}
		current, selected := document.Plugins[manifest.PluginID]
		if selected && sameArtifact(current, next) {
			if err := verifyExistingBundle(finalDir, digest, manifestSHA, executableRel, executableSHA); err != nil {
				return err
			}
			configRollback, err = installConfigDefaults(ctx, projectRoot, finalDir, manifest.PluginID, manifest.PluginVersion, digest)
			if err != nil {
				return err
			}
			if _, ok := ledger.Bundles[ledgerKey]; !ok {
				ledger.Bundles[ledgerKey] = receipt
				if err := writeLedger(projectRoot, ledger); err != nil {
					return err
				}
			}
			result.Revision = current.Revision
			return nil
		}
		if selected {
			if err := references.CheckPluginUnreferenced(ctx, manifest.PluginID); err != nil {
				return err
			}
		}
		if len(document.PluginRevisions) >= plugins.MaxRegistrations && document.PluginRevisions[manifest.PluginID] == 0 {
			return errors.New("project plugin revision history is full")
		}
		if len(document.Plugins) >= plugins.MaxRegistrations && !selected {
			return errors.New("project plugin selections are full")
		}
		previous := document.PluginRevisions[manifest.PluginID]
		if previous == int64(^uint64(0)>>1) {
			return errors.New("plugin revision exhausted")
		}
		idDir := filepath.Dir(filepath.Dir(finalDir))
		versionDir := filepath.Dir(finalDir)
		_, idStatErr := os.Lstat(idDir)
		if idStatErr != nil && !errors.Is(idStatErr, os.ErrNotExist) {
			return idStatErr
		}
		_, versionStatErr := os.Lstat(versionDir)
		if versionStatErr != nil && !errors.Is(versionStatErr, os.ErrNotExist) {
			return versionStatErr
		}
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
		created := false
		if _, err := os.Lstat(finalDir); errors.Is(err, os.ErrNotExist) {
			if err := makeReadOnly(stage); err != nil {
				return err
			}
			if err := os.Rename(stage, finalDir); err != nil {
				return err
			}
			created = true
			if err := syncDirectory(filepath.Dir(finalDir)); err != nil {
				return errors.Join(err, cleanupNewBundle(finalDir, digest, manifestSHA, executableRel, executableSHA,
					errors.Is(versionStatErr, os.ErrNotExist), errors.Is(idStatErr, os.ErrNotExist)))
			}
		} else if err != nil {
			return err
		} else if err := verifyExistingBundle(finalDir, digest, manifestSHA, executableRel, executableSHA); err != nil {
			return err
		}
		configRollback, err = installConfigDefaults(ctx, projectRoot, finalDir, manifest.PluginID, manifest.PluginVersion, digest)
		if err != nil {
			if created {
				return errors.Join(err, cleanupNewBundle(finalDir, digest, manifestSHA, executableRel, executableSHA,
					errors.Is(versionStatErr, os.ErrNotExist), errors.Is(idStatErr, os.ErrNotExist)))
			}
			return err
		}
		if _, recorded := ledger.Bundles[ledgerKey]; !recorded {
			ledger.Bundles[ledgerKey] = receipt
			if err := writeLedger(projectRoot, ledger); err != nil {
				if created {
					return errors.Join(err, cleanupNewBundle(finalDir, digest, manifestSHA, executableRel, executableSHA,
						errors.Is(versionStatErr, os.ErrNotExist), errors.Is(idStatErr, os.ErrNotExist)))
				}
				return err
			}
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
	})
	if err != nil {
		if configRollback != nil {
			err = errors.Join(err, configRollback())
		}
		return Result{}, err
	}
	return result, nil
}

func sameArtifact(current, next toolchain.Plugin) bool {
	return current.Source == next.Source && current.SourceRef == next.SourceRef && current.ArchiveSHA256 == next.ArchiveSHA256 &&
		current.Version == next.Version && current.Manifest == next.Manifest &&
		current.ManifestSHA256 == next.ManifestSHA256 && current.ExecutableSHA256 == next.ExecutableSHA256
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
			return nil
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
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var size [8]byte
		if entry.IsDir() {
			_, _ = hash.Write([]byte{0})
		} else {
			_, _ = hash.Write([]byte{1})
		}
		binary.BigEndian.PutUint64(size[:], uint64(len(rel)))
		_, _ = hash.Write(size[:])
		_, _ = hash.Write([]byte(rel))
		if entry.IsDir() {
			return nil
		}
		binary.BigEndian.PutUint64(size[:], uint64(info.Size()))
		_, _ = hash.Write(size[:])
		if info.Mode().Perm()&0o100 != 0 {
			_, _ = hash.Write([]byte{1})
		} else {
			_, _ = hash.Write([]byte{0})
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		_, err = io.Copy(hash, file)
		return errors.Join(err, file.Close())
	})
	return hex.EncodeToString(hash.Sum(nil)), err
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
	actual, err := bundleDigest(path)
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

func cleanupNewBundle(path, digest, manifestSHA, executableRel, executableSHA string, removeVersionDir, removeIDDir bool) error {
	if err := verifyExistingBundle(path, digest, manifestSHA, executableRel, executableSHA); err != nil {
		return fmt.Errorf("new plugin bundle changed before cleanup: %w", err)
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	if removeVersionDir {
		if err := os.Remove(filepath.Dir(path)); err != nil && !errors.Is(err, syscall.ENOTEMPTY) {
			return err
		}
	}
	if removeIDDir {
		if err := os.Remove(filepath.Dir(filepath.Dir(path))); err != nil && !errors.Is(err, syscall.ENOTEMPTY) {
			return err
		}
	}
	return nil
}
