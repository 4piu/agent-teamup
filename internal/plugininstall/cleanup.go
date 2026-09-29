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
		stages, stageProblems := cleanupInstallStages(projectRoot)
		result.StagesRemoved = stages
		result.Problems = append(result.Problems, stageProblems...)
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
		for _, key := range keys {
			if selected[filepath.Join(key, "manifest.json")] {
				continue
			}
			receipt := ledger.Bundles[key]
			if err := removeOwnedBundle(projectRoot, key, receipt); err != nil {
				result.Problems = append(result.Problems, fmt.Sprintf("%s: %v", key, err))
				continue
			}
			delete(ledger.Bundles, key)
			changed = true
			result.Removed = append(result.Removed, key)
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

// InstallBundle holds the lifecycle lock from before it creates an .install-
// stage until that stage is either published or removed. Therefore any stage
// found under this lock is abandoned. Download and package stages are guarded
// by the separate acquisition lock and are not touched here.
func cleanupInstallStages(root string) ([]string, []string) {
	store := filepath.Join(root, ".teamup", "plugins")
	entries, err := os.ReadDir(store)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []string{fmt.Sprintf("inspect install stages: %v", err)}
	}
	var removed, problems []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, ".install-") {
			continue
		}
		if !validInstallStageName(name) {
			problems = append(problems, fmt.Sprintf("unrecognized install stage name %q retained", name))
			continue
		}
		path := filepath.Join(store, name)
		files, dirs, err := inspectInstallStage(path)
		if err != nil {
			problems = append(problems, fmt.Sprintf("install stage %q retained: %v", name, err))
			continue
		}
		for _, file := range files {
			if err = os.Remove(file); err != nil {
				break
			}
		}
		if err == nil {
			sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
			for _, dir := range dirs {
				if err = os.Remove(dir); err != nil {
					break
				}
			}
		}
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("install stage %q removal incomplete: %v", name, err))
			continue
		}
		removed = append(removed, name)
	}
	return removed, problems
}

func validInstallStageName(name string) bool {
	suffix, ok := strings.CutPrefix(name, ".install-")
	if !ok || len(suffix) < 6 {
		return false
	}
	for _, char := range suffix {
		if !((char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9')) {
			return false
		}
	}
	return true
}

func inspectInstallStage(root string) ([]string, []string, error) {
	files, dirs := []string{}, []string{}
	var total int64
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if len(dirs) >= maxBundleFiles || strings.Count(strings.TrimPrefix(path, root), string(filepath.Separator)) > 16 {
				return errors.New("stage directory count or depth exceeds bundle limit")
			}
			if err := checkDirectory(path); err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode().Perm() != 0o700 {
				return fmt.Errorf("stage directory mode changed: %s", path)
			}
			if path != root {
				dirs = append(dirs, path)
			}
			return nil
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
			return fmt.Errorf("stage file has multiple links: %s", path)
		}
		if mode := info.Mode().Perm(); mode != 0o400 && mode != 0o500 && mode != 0o600 && mode != 0o700 {
			return fmt.Errorf("stage file mode changed: %s", path)
		}
		files = append(files, path)
		total += info.Size()
		if len(files) > maxBundleFiles || total > maxBundleBytes {
			return errors.New("stage exceeds bundle size or file limit")
		}
		return nil
	})
	return files, dirs, err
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
	bundle := filepath.Join(root, ".teamup", key)
	if err := verifyReceiptTree(bundle, receipt.Files, receipt.Directories); err != nil {
		return fmt.Errorf("bundle differs from installer receipt: %w", err)
	}
	// A packaged default candidate is immutable and independently inventoried.
	// Never touch the mutable active configuration tree.
	if hasConfigDefaults(receipt) {
		candidate := filepath.Join(root, ".teamup", "plugin-config", receipt.PluginID, "defaults", receipt.Version+"-"+receipt.Digest)
		files, dirs := configReceiptTree(receipt)
		if err := verifyReceiptTree(candidate, files, dirs); err != nil {
			return fmt.Errorf("config default candidate differs from installer receipt: %w", err)
		}
		if err := removeReceiptTree(candidate, files, dirs); err != nil {
			return fmt.Errorf("remove config default candidate: %w", err)
		}
		_ = os.Remove(filepath.Dir(candidate)) // retain nonempty/user-owned siblings
	}
	if err := removeReceiptTree(bundle, receipt.Files, receipt.Directories); err != nil {
		return fmt.Errorf("remove bundle: %w", err)
	}
	_ = os.Remove(filepath.Dir(bundle))
	_ = os.Remove(filepath.Dir(filepath.Dir(bundle)))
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
