package plugininstall

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

// CleanupResult reports maintenance independently of a successful install.
// Deferred and Problems are intentionally visible: neither permits the
// manager to claim that an old bundle was removed.
type CleanupResult struct {
	Removed       []string
	StagesRemoved []string
	Deferred      string
	Problems      []string
}

// CleanupSuperseded removes only verified, unselected installer-owned bundles
// when no server process can still have a bundle pinned. It takes the runtime
// lifecycle lock before the toolchain lock, matching the manager install path.
// The manager may already hold the outer acquisition lock; this cleanup does
// not reacquire it or touch .download-/.package- stages.
func CleanupSuperseded(ctx context.Context, projectRoot string) (CleanupResult, error) {
	binding, err := project.ReadBinding(filepath.Join(projectRoot, ".teamup", "project.json"))
	if err != nil {
		return CleanupResult{}, err
	}
	paths, err := localruntime.ResolvePaths(projectRoot, binding.ProjectID)
	if err != nil {
		return CleanupResult{}, err
	}
	lock, err := localruntime.AcquireLifecycleLock(ctx, paths.LifecycleLock)
	if err != nil {
		return CleanupResult{}, err
	}
	defer lock.Release()
	return cleanupSupersededLocked(ctx, projectRoot, paths.DescriptorPath, paths.SocketPath)
}

func cleanupSupersededLocked(ctx context.Context, projectRoot, descriptorPath, socketPath string) (CleanupResult, error) {
	var result CleanupResult
	err := toolchain.Update(projectRoot, func(document *toolchain.Document) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ledger, _, err := readLedger(projectRoot)
		if err != nil {
			return err
		}
		stages, err := recoverOwnedStages(projectRoot, ledger)
		if err != nil {
			result.Problems = append(result.Problems, fmt.Sprintf("interrupted plugin publication retained: %v", err))
			return nil
		}
		result.StagesRemoved = stages
		result.Deferred = serverCleanupBarrier(descriptorPath, socketPath)
		if result.Deferred != "" {
			return nil
		}
		keys := make([]string, 0, len(ledger.Bundles))
		for key := range ledger.Bundles {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		selected := make(map[string]bool, len(document.Plugins))
		for _, pin := range document.Plugins {
			selected[filepath.Clean(strings.TrimPrefix(pin.Manifest, ".teamup"+string(filepath.Separator)))] = true
		}
		changed := false
		var removable []string
		for _, key := range keys {
			if selected[filepath.Join(key, "manifest.json")] {
				continue
			}
			receipt := ledger.Bundles[key]
			if err := verifyOwnedBundleRemoval(projectRoot, key, receipt); err != nil {
				result.Problems = append(result.Problems, fmt.Sprintf("%s: %v", key, err))
				return nil
			}
			removable = append(removable, key)
		}
		for _, key := range removable {
			receipt := ledger.Bundles[key]
			if err := removeOwnedBundle(projectRoot, key, receipt); err != nil {
				result.Problems = append(result.Problems, fmt.Sprintf("%s: %v", key, err))
				return nil
			}
			delete(ledger.Bundles, key)
			changed = true
			result.Removed = append(result.Removed, key)
		}
		for id := range ledger.ConfigOwners {
			active := filepath.Join(projectRoot, ".teamup", "plugin-config", id, "active")
			if _, err := os.Lstat(active); errors.Is(err, os.ErrNotExist) {
				delete(ledger.ConfigOwners, id)
				changed = true
			} else if err != nil {
				result.Problems = append(result.Problems, fmt.Sprintf("inspect owned active config %s: %v", id, err))
				return nil
			}
		}
		if changed {
			if err := writeLedger(projectRoot, ledger); err != nil {
				return err
			}
		}
		return nil
	})
	return result, err
}

type ownedStage struct {
	path      string
	files     map[string]bundleFile
	dirs      []string
	fileModes func(bundleFile) map[os.FileMode]bool
}

type inspectedStage struct {
	stage ownedStage
	files []string
	dirs  []string
}

// recoverOwnedStages removes only exact stage paths derived from durable
// receipts. It first validates every present stage and rejects any unrecorded
// stage name, so one unknown member cannot cause a misleading partial cleanup.
func recoverOwnedStages(root string, ledger bundleLedger) ([]string, error) {
	expected := map[string]ownedStage{}
	for _, receipt := range ledger.Bundles {
		bundle := ownedStage{path: bundleStagePath(root, receipt), files: receipt.Files, dirs: receipt.Directories,
			fileModes: func(file bundleFile) map[os.FileMode]bool {
				if file.Executable {
					return map[os.FileMode]bool{0o700: true, 0o500: true}
				}
				return map[os.FileMode]bool{0o600: true, 0o400: true}
			}}
		expected[bundle.path] = bundle
		if !hasConfigDefaults(receipt) {
			continue
		}
		files, dirs := configReceiptTree(receipt)
		candidate := ownedStage{path: configCandidateStagePath(root, receipt), files: files, dirs: dirs,
			fileModes: func(bundleFile) map[os.FileMode]bool { return map[os.FileMode]bool{0o400: true} }}
		active := ownedStage{path: configActiveStagePath(root, receipt), files: files, dirs: dirs,
			fileModes: func(bundleFile) map[os.FileMode]bool { return map[os.FileMode]bool{0o600: true} }}
		expected[candidate.path], expected[active.path] = candidate, active
	}
	if unknown, err := findUnknownPublicationStages(root, expected); err != nil {
		return nil, err
	} else if len(unknown) != 0 {
		return nil, fmt.Errorf("unrecorded publication stage %s", strings.Join(unknown, ", "))
	}
	paths := make([]string, 0, len(expected))
	for path := range expected {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	inspected := make([]inspectedStage, 0, len(paths))
	for _, path := range paths {
		stage, present, err := inspectOwnedStage(expected[path])
		if err != nil {
			return nil, fmt.Errorf("stage %s retained: %w", path, err)
		}
		if present {
			inspected = append(inspected, stage)
		}
	}
	removed := make([]string, 0, len(inspected))
	for _, stage := range inspected {
		for _, file := range stage.files {
			if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, fmt.Errorf("remove verified stage file %s: %w", file, err)
			}
		}
		sort.Slice(stage.dirs, func(i, j int) bool { return len(stage.dirs[i]) > len(stage.dirs[j]) })
		for _, dir := range stage.dirs {
			if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, fmt.Errorf("remove verified stage directory %s: %w", dir, err)
			}
		}
		if err := os.Remove(stage.stage.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, fmt.Errorf("remove verified stage %s: %w", stage.stage.path, err)
		}
		rel, _ := filepath.Rel(filepath.Join(root, ".teamup"), stage.stage.path)
		removed = append(removed, rel)
	}
	return removed, nil
}

func inspectOwnedStage(stage ownedStage) (inspectedStage, bool, error) {
	if _, err := os.Lstat(stage.path); errors.Is(err, os.ErrNotExist) {
		return inspectedStage{}, false, nil
	} else if err != nil {
		return inspectedStage{}, false, err
	}
	allowedDirs := map[string]bool{".": true}
	for _, dir := range stage.dirs {
		allowedDirs[dir] = true
	}
	result := inspectedStage{stage: stage}
	err := filepath.WalkDir(stage.path, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(stage.path, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if !allowedDirs[rel] {
				return fmt.Errorf("unrecorded directory %s", rel)
			}
			if err := checkPrivateConfigDirectory(path); err != nil {
				return err
			}
			if rel != "." {
				result.dirs = append(result.dirs, path)
			}
			return nil
		}
		receipt, ok := stage.files[rel]
		if !ok {
			return fmt.Errorf("unrecorded file %s", rel)
		}
		if err := checkRegular(path); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 {
			return fmt.Errorf("file has multiple links: %s", rel)
		}
		if !stage.fileModes(receipt)[info.Mode().Perm()] {
			return fmt.Errorf("file mode changed: %s", rel)
		}
		digest, err := toolchain.SHA256File(path)
		if err != nil || digest != receipt.SHA256 {
			return fmt.Errorf("file content changed: %s", rel)
		}
		result.files = append(result.files, path)
		return nil
	})
	return result, true, err
}

func verifyCompleteOwnedStage(stage ownedStage) error {
	inspected, present, err := inspectOwnedStage(stage)
	if err != nil {
		return err
	}
	if !present || len(inspected.files) != len(stage.files) || len(inspected.dirs) != len(stage.dirs) {
		return errors.New("publication stage is incomplete")
	}
	return nil
}

func findUnknownPublicationStages(root string, expected map[string]ownedStage) ([]string, error) {
	var unknown []string
	pluginsRoot := filepath.Join(root, ".teamup", "plugins")
	if err := findUnknownStageChildren(root, pluginsRoot, ".install-", expected, &unknown); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	configRoot := filepath.Join(root, ".teamup", "plugin-config")
	ids, err := os.ReadDir(configRoot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, id := range ids {
		idDir := filepath.Join(configRoot, id.Name())
		if err := findUnknownStageChildren(root, idDir, ".active-", expected, &unknown); err != nil {
			return nil, err
		}
		if err := findUnknownStageChildren(root, filepath.Join(idDir, "defaults"), ".candidate-", expected, &unknown); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	sort.Strings(unknown)
	return unknown, nil
}

func findUnknownStageChildren(root, directory, prefix string, expected map[string]ownedStage, unknown *[]string) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		if _, ok := expected[path]; ok {
			continue
		}
		rel, _ := filepath.Rel(filepath.Join(root, ".teamup"), path)
		*unknown = append(*unknown, rel)
	}
	return nil
}

// A valid live process is conservatively a barrier even if health is down or
// the service is disabled: its server-lifetime pin is not inferred from the
// current selection. Missing or PID-reused processes prove the pin is gone.
func serverCleanupBarrier(descriptorPath, socketPath string) string {
	descriptor, err := localruntime.ReadDescriptor(descriptorPath)
	if errors.Is(err, os.ErrNotExist) {
		// The child can remove its descriptor before exiting. Require the
		// corresponding endpoint to be absent too, while holding the lifecycle
		// lock. Out-of-band deletion of both from a live server is unsupported
		// tampering, not a reason to invent a second lease registry.
		return endpointCleanupBarrier(socketPath)
	}
	if err != nil {
		return fmt.Sprintf("server descriptor could not be verified: %v", err)
	}
	ticks, err := localruntime.ProcessStartTicks(descriptor.PID)
	if errors.Is(err, os.ErrNotExist) || err == nil && ticks != descriptor.ProcessStartTicks {
		return endpointCleanupBarrier(socketPath)
	}
	if err != nil {
		return fmt.Sprintf("server process identity could not be verified: %v", err)
	}
	return "server process is live; old bundles may remain pinned"
}

func endpointCleanupBarrier(socketPath string) string {
	connection, err := net.DialTimeout("unix", socketPath, 200*time.Millisecond)
	if err == nil {
		_ = connection.Close()
		return "server endpoint remains bound"
	}
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return ""
	}
	return fmt.Sprintf("server endpoint absence could not be verified: %v", err)
}

func removeOwnedBundle(root, key string, receipt bundleReceipt) error {
	if err := verifyOwnedBundleRemoval(root, key, receipt); err != nil {
		return err
	}
	bundle := filepath.Join(root, ".teamup", key)
	// A packaged default candidate is immutable and independently inventoried.
	// Never touch the mutable active configuration tree.
	if hasConfigDefaults(receipt) {
		candidate := filepath.Join(root, ".teamup", "plugin-config", receipt.PluginID, "defaults", receipt.Version+"-"+receipt.Digest)
		files, dirs := configReceiptTree(receipt)
		if err := removeReceiptTree(candidate, files, dirs); err != nil {
			return fmt.Errorf("remove config default candidate: %w", err)
		}
		defaults := filepath.Dir(candidate)
		idDir := filepath.Dir(defaults)
		_ = os.Remove(defaults) // retain nonempty/user-owned siblings
		_ = os.Remove(idDir)    // active or unknown contents keep their parent
		_ = os.Remove(filepath.Dir(idDir))
	}
	if err := removeReceiptTree(bundle, receipt.Files, receipt.Directories); err != nil {
		return fmt.Errorf("remove bundle: %w", err)
	}
	_ = os.Remove(filepath.Dir(bundle))
	_ = os.Remove(filepath.Dir(filepath.Dir(bundle)))
	return nil
}

func verifyOwnedBundleRemoval(root, key string, receipt bundleReceipt) error {
	bundle := filepath.Join(root, ".teamup", key)
	if err := verifyReceiptTree(bundle, receipt.Files, receipt.Directories); err != nil {
		return fmt.Errorf("bundle differs from installer receipt: %w", err)
	}
	if hasConfigDefaults(receipt) {
		candidate := configCandidatePath(root, receipt)
		files, dirs := configReceiptTree(receipt)
		if err := verifyReceiptTree(candidate, files, dirs); err != nil {
			return fmt.Errorf("config default candidate differs from installer receipt: %w", err)
		}
	}
	return nil
}

func hasConfigDefaults(receipt bundleReceipt) bool {
	for _, directory := range receipt.Directories {
		if directory == "config-defaults" {
			return true
		}
	}
	return false
}

func configReceiptTree(receipt bundleReceipt) (map[string]bundleFile, []string) {
	files := map[string]bundleFile{}
	var dirs []string
	prefix := "config-defaults" + string(filepath.Separator)
	for name, file := range receipt.Files {
		if child, ok := strings.CutPrefix(name, prefix); ok {
			files[child] = bundleFile{SHA256: file.SHA256}
		}
	}
	for _, dir := range receipt.Directories {
		if child, ok := strings.CutPrefix(dir, prefix); ok {
			dirs = append(dirs, child)
		}
	}
	return files, dirs
}

// verifyReceiptTree allows absent recorded members only to resume an
// interrupted previous cleanup. Every present member must still match its
// exact receipt, and no unrecorded member is ever removed.
func verifyReceiptTree(root string, files map[string]bundleFile, dirs []string) error {
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	allowedDirs := map[string]bool{".": true}
	for _, dir := range dirs {
		allowedDirs[dir] = true
	}
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if !allowedDirs[rel] {
				return fmt.Errorf("unrecorded directory %s", rel)
			}
			return checkDirectory(path)
		}
		receipt, ok := files[rel]
		if !ok {
			return fmt.Errorf("unrecorded file %s", rel)
		}
		if err := checkRegular(path); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 {
			return fmt.Errorf("file has multiple links: %s", rel)
		}
		mode := os.FileMode(0o400)
		if receipt.Executable {
			mode = 0o500
		}
		if info.Mode().Perm() != mode {
			return fmt.Errorf("file mode changed: %s", rel)
		}
		digest, err := toolchain.SHA256File(path)
		if err != nil || digest != receipt.SHA256 {
			return fmt.Errorf("file content changed: %s", rel)
		}
		return nil
	})
}

func removeReceiptTree(root string, files map[string]bundleFile, dirs []string) error {
	for rel := range files {
		if err := os.Remove(filepath.Join(root, rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, rel := range dirs {
		if err := os.Remove(filepath.Join(root, rel)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Remove(root); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
