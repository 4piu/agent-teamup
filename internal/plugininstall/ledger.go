package plugininstall

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const (
	ledgerFormatVersion = 2
	maxLedgerBytes      = 8 << 20
	ledgerName          = "plugin-bundles.json"
)

type bundleFile struct {
	SHA256     string `json:"sha256"`
	Executable bool   `json:"executable"`
}

type bundleReceipt struct {
	PluginID         string                `json:"plugin_id"`
	Version          string                `json:"version"`
	Digest           string                `json:"bundle_sha256"`
	ManifestSHA256   string                `json:"manifest_sha256"`
	Executable       string                `json:"executable"`
	ExecutableSHA256 string                `json:"executable_sha256"`
	Files            map[string]bundleFile `json:"files"`
	Directories      []string              `json:"directories"`
}

type bundleLedger struct {
	FormatVersion int                        `json:"format_version"`
	Bundles       map[string]bundleReceipt   `json:"bundles"`
	ConfigOwners  map[string]configOwnership `json:"config_owners"`
}

type configOwnership struct {
	Active string `json:"active"`
}

// OwnedBundle is one exact installer-owned artifact, whether selected or not.
type OwnedBundle struct {
	Path           string
	PluginID       string
	Version        string
	Digest         string
	ManifestPath   string
	ExecutablePath string
}

// OwnedInventory names every installer-owned path and its expected file hash.
// Missing recorded paths are tolerated so an interrupted destroy can resume.
type OwnedInventory struct {
	LedgerPath  string
	Files       map[string]string
	Directories []string
	Bundles     []OwnedBundle
}

func ledgerPath(root string) string { return filepath.Join(root, ".teamup", ledgerName) }

func bundleKey(receipt bundleReceipt) string {
	return filepath.Join("plugins", receipt.PluginID, receipt.Version, receipt.Digest)
}

func bundleStagePath(root string, receipt bundleReceipt) string {
	return filepath.Join(root, ".teamup", "plugins", ".install-"+receipt.Digest)
}

func configCandidatePath(root string, receipt bundleReceipt) string {
	return filepath.Join(root, ".teamup", "plugin-config", receipt.PluginID, "defaults", receipt.Version+"-"+receipt.Digest)
}

func configCandidateStagePath(root string, receipt bundleReceipt) string {
	return filepath.Join(root, ".teamup", "plugin-config", receipt.PluginID, "defaults", ".candidate-"+receipt.Digest)
}

func configActiveStagePath(root string, receipt bundleReceipt) string {
	return filepath.Join(root, ".teamup", "plugin-config", receipt.PluginID, ".active-"+receipt.Digest)
}

func newLedger() bundleLedger {
	return bundleLedger{FormatVersion: ledgerFormatVersion, Bundles: map[string]bundleReceipt{}, ConfigOwners: map[string]configOwnership{}}
}

func readLedger(root string) (bundleLedger, bool, error) {
	path := ledgerPath(root)
	if err := checkRegular(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return newLedger(), false, nil
		}
		return bundleLedger{}, false, fmt.Errorf("plugin bundle ledger: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return bundleLedger{}, false, err
	}
	if info.Size() > maxLedgerBytes {
		return bundleLedger{}, false, errors.New("plugin bundle ledger exceeds size limit")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return bundleLedger{}, false, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var ledger bundleLedger
	if err := decoder.Decode(&ledger); err != nil {
		return bundleLedger{}, false, fmt.Errorf("decode plugin bundle ledger: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return bundleLedger{}, false, errors.New("plugin bundle ledger has trailing data")
	}
	canonical, err := json.Marshal(ledger)
	if err != nil || !bytes.Equal(data, append(canonical, '\n')) {
		return bundleLedger{}, false, errors.New("plugin bundle ledger is not canonical JSON")
	}
	if err := validateLedger(ledger); err != nil {
		return bundleLedger{}, false, err
	}
	return ledger, true, nil
}

func writeLedger(root string, ledger bundleLedger) error {
	if err := validateLedger(ledger); err != nil {
		return err
	}
	data, err := json.Marshal(ledger)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if len(data) > maxLedgerBytes {
		return errors.New("plugin bundle ledger exceeds size limit")
	}
	directory := filepath.Join(root, ".teamup")
	temp, err := os.CreateTemp(directory, ".plugin-bundles-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := errors.Join(temp.Sync(), temp.Close()); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), ledgerPath(root)); err != nil {
		return err
	}
	return syncDirectory(directory)
}

func validateLedger(ledger bundleLedger) error {
	if ledger.FormatVersion != ledgerFormatVersion || ledger.Bundles == nil || ledger.ConfigOwners == nil {
		return errors.New("invalid plugin bundle ledger format or size")
	}
	for id, owner := range ledger.ConfigOwners {
		expected := filepath.Join("plugin-config", id, "active")
		if plugins.ValidatePluginID(id) != nil || owner.Active != expected {
			return fmt.Errorf("invalid plugin config ownership %q", id)
		}
	}
	for key, receipt := range ledger.Bundles {
		parts := strings.Split(key, string(filepath.Separator))
		if len(parts) != 4 || parts[0] != "plugins" ||
			plugins.ValidatePluginID(parts[1]) != nil || !safePathPart(parts[2]) || !validDigest(parts[3]) ||
			receipt.PluginID != parts[1] || receipt.Version != parts[2] || receipt.Digest != parts[3] {
			return fmt.Errorf("invalid plugin bundle ledger key %q", key)
		}
		if !validDigest(receipt.ManifestSHA256) || !validDigest(receipt.ExecutableSHA256) ||
			!safeRelative(receipt.Executable) || len(receipt.Files) < 3 || len(receipt.Files) > maxBundleFiles ||
			len(receipt.Directories) > maxBundleFiles {
			return fmt.Errorf("invalid plugin bundle receipt %q", key)
		}
		for _, required := range []string{"manifest.json", receipt.Executable, "THIRD_PARTY_NOTICES.txt"} {
			if _, present := receipt.Files[required]; !present {
				return fmt.Errorf("plugin bundle %q lacks required file %q", key, required)
			}
		}
		if receipt.Files["manifest.json"].SHA256 != receipt.ManifestSHA256 ||
			receipt.Files[receipt.Executable].SHA256 != receipt.ExecutableSHA256 ||
			!receipt.Files[receipt.Executable].Executable {
			return fmt.Errorf("plugin bundle %q identity hashes differ", key)
		}
		dirs := map[string]bool{}
		for _, dir := range receipt.Directories {
			if !safeRelative(dir) || dirs[dir] || strings.Count(dir, string(filepath.Separator)) >= 16 {
				return fmt.Errorf("plugin bundle %q has unsafe directory %q", key, dir)
			}
			dirs[dir] = true
		}
		for name, file := range receipt.Files {
			if !safeRelative(name) || name == ledgerName || dirs[name] || !validDigest(file.SHA256) {
				return fmt.Errorf("plugin bundle %q has unsafe file %q", key, name)
			}
			for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
				if !dirs[parent] {
					return fmt.Errorf("plugin bundle %q lacks parent directory %q", key, parent)
				}
			}
		}
	}
	return nil
}

func validDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func receiptFromBundle(path, pluginID, version, digest, manifestSHA, executable, executableSHA string) (bundleReceipt, error) {
	receipt := bundleReceipt{PluginID: pluginID, Version: version, Digest: digest,
		ManifestSHA256: manifestSHA, Executable: executable, ExecutableSHA256: executableSHA,
		Files: map[string]bundleFile{}, Directories: []string{}}
	err := filepath.WalkDir(path, func(member string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(path, member)
		if err != nil || rel == "." {
			return err
		}
		if entry.IsDir() {
			receipt.Directories = append(receipt.Directories, rel)
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		sha, err := toolchain.SHA256File(member)
		if err != nil {
			return err
		}
		receipt.Files[rel] = bundleFile{SHA256: sha, Executable: info.Mode().Perm()&0o100 != 0}
		return nil
	})
	return receipt, err
}

// InspectOwnedBundles validates the private project ledger and every present
// plugin-store path. A missing recorded path is allowed only to support
// retrying an interrupted project destroy; unknown or changed paths fail.
func InspectOwnedBundles(projectRoot string) (OwnedInventory, error) {
	if !filepath.IsAbs(projectRoot) || filepath.Clean(projectRoot) != projectRoot {
		return OwnedInventory{}, errors.New("project root must be clean and absolute")
	}
	if err := checkDirectory(filepath.Join(projectRoot, ".teamup")); err != nil {
		return OwnedInventory{}, err
	}
	ledger, exists, err := readLedger(projectRoot)
	if err != nil {
		return OwnedInventory{}, err
	}
	result := OwnedInventory{LedgerPath: ledgerPath(projectRoot), Files: map[string]string{}}
	store := filepath.Join(projectRoot, ".teamup", "plugins")
	allowedDirs := map[string]bool{store: true}
	executableModes := map[string]bool{}
	stageModes := map[string]map[os.FileMode]bool{}
	for key, receipt := range ledger.Bundles {
		bundle := filepath.Join(projectRoot, ".teamup", key)
		idDir := filepath.Dir(filepath.Dir(bundle))
		versionDir := filepath.Dir(bundle)
		for _, dir := range []string{idDir, versionDir, bundle} {
			allowedDirs[dir] = true
		}
		for _, rel := range receipt.Directories {
			allowedDirs[filepath.Join(bundle, rel)] = true
		}
		for rel, file := range receipt.Files {
			absolute := filepath.Join(bundle, rel)
			result.Files[absolute] = file.SHA256
			executableModes[absolute] = file.Executable
		}
		stage := ownedStage{path: bundleStagePath(projectRoot, receipt), files: receipt.Files, dirs: receipt.Directories,
			fileModes: func(file bundleFile) map[os.FileMode]bool {
				if file.Executable {
					return map[os.FileMode]bool{0o700: true, 0o500: true}
				}
				return map[os.FileMode]bool{0o600: true, 0o400: true}
			}}
		inspected, present, err := inspectOwnedStage(stage)
		if err != nil {
			return OwnedInventory{}, fmt.Errorf("managed plugin stage differs from ledger: %w", err)
		}
		if present {
			allowedDirs[stage.path] = true
			for _, dir := range inspected.dirs {
				allowedDirs[dir] = true
			}
			for _, path := range inspected.files {
				rel, _ := filepath.Rel(stage.path, path)
				result.Files[path] = receipt.Files[rel].SHA256
				stageModes[path] = stage.fileModes(receipt.Files[rel])
			}
		}
	}
	for dir := range allowedDirs {
		if dir != store {
			result.Directories = append(result.Directories, dir)
		}
	}
	sort.Strings(result.Directories)
	if _, err := os.Lstat(store); errors.Is(err, os.ErrNotExist) {
		if exists && len(ledger.Bundles) != 0 {
			return result, nil
		}
		return result, nil
	} else if err != nil {
		return OwnedInventory{}, err
	}
	if err := filepath.WalkDir(store, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if !allowedDirs[path] {
				return fmt.Errorf("unrecorded managed plugin directory %s", path)
			}
			return checkDirectory(path)
		}
		expected, ok := result.Files[path]
		if !ok {
			return fmt.Errorf("unrecorded managed plugin file %s", path)
		}
		if err := checkRegular(path); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		expectedMode := os.FileMode(0o400)
		validMode := false
		if modes, staged := stageModes[path]; staged {
			validMode = modes[info.Mode().Perm()]
		} else {
			if executableModes[path] {
				expectedMode = 0o500
			}
			validMode = info.Mode().Perm() == expectedMode
		}
		if !validMode {
			return fmt.Errorf("managed plugin file has changed mode: %s", path)
		}
		actual, err := toolchain.SHA256File(path)
		if err != nil || actual != expected {
			return fmt.Errorf("managed plugin file differs from ledger: %s", path)
		}
		return nil
	}); err != nil {
		return OwnedInventory{}, err
	}
	if !exists {
		entries, err := os.ReadDir(store)
		if err != nil {
			return OwnedInventory{}, err
		}
		if len(entries) != 0 {
			return OwnedInventory{}, errors.New("managed plugin store has files without ownership ledger")
		}
	}
	for key, receipt := range ledger.Bundles {
		bundle := filepath.Join(projectRoot, ".teamup", key)
		complete := true
		if _, err := os.Lstat(bundle); errors.Is(err, os.ErrNotExist) {
			complete = false
		} else if err != nil {
			return OwnedInventory{}, err
		}
		for rel := range receipt.Files {
			if _, err := os.Lstat(filepath.Join(bundle, rel)); errors.Is(err, os.ErrNotExist) {
				complete = false
				break
			} else if err != nil {
				return OwnedInventory{}, err
			}
		}
		if !complete {
			continue
		}
		actual, err := bundleDigest(bundle)
		if err != nil || actual != receipt.Digest {
			return OwnedInventory{}, fmt.Errorf("managed plugin bundle differs from ledger: %s", bundle)
		}
		manifest, err := plugins.LoadManifest(filepath.Join(bundle, "manifest.json"))
		if err != nil || manifest.PluginID != receipt.PluginID || manifest.PluginVersion != receipt.Version ||
			manifest.Entrypoint.Executable != filepath.Join(bundle, receipt.Executable) {
			return OwnedInventory{}, fmt.Errorf("managed plugin manifest differs from ledger: %s", bundle)
		}
		result.Bundles = append(result.Bundles, OwnedBundle{Path: bundle, PluginID: receipt.PluginID,
			Version: receipt.Version, Digest: receipt.Digest,
			ManifestPath: filepath.Join(bundle, "manifest.json"), ExecutablePath: filepath.Join(bundle, receipt.Executable)})
	}
	sort.Slice(result.Bundles, func(i, j int) bool { return result.Bundles[i].Path < result.Bundles[j].Path })
	return result, nil
}
