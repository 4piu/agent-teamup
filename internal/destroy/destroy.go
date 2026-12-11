// Package destroy plans and executes bounded removal of one Teamup project.
// It never touches native harness conversations or user-level configuration.
package destroy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/amp"
	"github.com/4piu/agent-teamup/internal/connectors/antigravity"
	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/connectors/codex"
	"github.com/4piu/agent-teamup/internal/connectors/copilot"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/plugininstall"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
	opencode "github.com/4piu/agent-teamup/opencodebootstrap"
)

const pluginStagingDir = "run/plugin-packages"

// Target is one exact path and operation shown by a dry run. Stop targets are
// removed by the normal server shutdown before Execute, never by this package.
type Target struct {
	Path   string `json:"path"`
	Action string `json:"action"` // remove, modify, or stop
	Kind   string `json:"kind"`   // project_state, connector, or runtime
}

// Plan is a read-only, complete ownership inventory for one bound project.
// Call Execute only after explicit room-history confirmation and normal server
// shutdown. A plan is single-use; Execute rebuilds and checks it under the
// project lifecycle lock before any deletion.
type Plan struct {
	Root         string   `json:"root"`
	ProjectID    string   `json:"project_id"`
	RequiresStop bool     `json:"requires_stop"`
	Targets      []Target `json:"targets"`
	// Retained lists entries under .teamup that Teamup does not recognize.
	// Destroy keeps them, and the directories that hold them, and reports them.
	Retained []string `json:"retained"`
	// RetainedLocks lists the Windows lock folder and its unrecognized entries.
	RetainedLocks []string `json:"retained_locks,omitempty"`

	snapshots         []snapshot
	connector         connectorPlans
	acquisitionStages packageacquire.StageInventory
}

type snapshot struct {
	path string
	mode fs.FileMode
	size int64
	hash string
	dev  uint64
	ino  uint64
}

type connectorPlans struct {
	amp         amp.BootstrapPlan
	antigravity antigravity.SetupPlan
	claude      claude.BootstrapPlan
	codex       codex.BootstrapPlan
	copilot     copilot.BootstrapPlan
	opencode    opencode.BootstrapPlan
}

// Preview examines the exact selected root without creating files or stopping
// processes. It rejects unexpected paths, symlinks, and unowned connector
// entries before returning a plan.
func Preview(ctx context.Context, root string) (Plan, error) {
	if ctx == nil {
		return Plan{}, errors.New("destroy: nil context")
	}
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == string(filepath.Separator) {
		return Plan{}, errors.New("destroy: project root must be clean and absolute")
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil || canonical != root {
		return Plan{}, errors.New("destroy: project root must be canonical")
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return Plan{}, errors.New("destroy: project root must be a real directory")
	}
	state := filepath.Join(root, ".teamup")
	if err := ownedDirectory(state); err != nil {
		return Plan{}, fmt.Errorf("destroy: state directory: %w", err)
	}
	binding, err := project.ReadBinding(filepath.Join(state, "project.json"))
	if err != nil {
		return Plan{}, fmt.Errorf("destroy: project binding: %w", err)
	}
	plan := Plan{Root: root, ProjectID: binding.ProjectID}
	tombstone := tombstonePath(root, binding.ProjectID)
	if _, err := os.Lstat(tombstone); err == nil {
		return Plan{}, fmt.Errorf("destroy: interrupted cleanup at %s; restore or resolve it before retrying", tombstone)
	} else if !errors.Is(err, os.ErrNotExist) {
		return Plan{}, fmt.Errorf("destroy: inspect cleanup staging path: %w", err)
	}
	if err := plan.planConnectors(); err != nil {
		return Plan{}, err
	}
	if err := plan.probeRuntimeSocket(); err != nil {
		return Plan{}, err
	}
	if err := plan.inventory(ctx); err != nil {
		return Plan{}, err
	}
	if err := plan.inventoryLockFolder(); err != nil {
		return Plan{}, err
	}
	return plan, nil
}

func (plan *Plan) probeRuntimeSocket() error {
	endpoint, err := localruntime.Endpoint(plan.ProjectID, os.Geteuid())
	if err != nil {
		return fmt.Errorf("destroy: runtime endpoint: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	connection, err := localruntime.DialVerified(ctx, endpoint)
	if err == nil {
		connection.Close()
		plan.RequiresStop = true
		plan.Targets = append(plan.Targets, Target{Path: endpoint, Action: "stop", Kind: "runtime"})
		return nil
	}
	if unboundEndpoint(err) {
		return nil
	}
	// A timeout, full accept queue, or unclassified transport error cannot
	// prove quiescence. Require normal server shutdown before state deletion.
	plan.RequiresStop = true
	plan.Targets = append(plan.Targets, Target{Path: endpoint, Action: "stop", Kind: "runtime"})
	return nil
}

func tombstonePath(root, projectID string) string {
	return filepath.Join(root, ".teamup.destroying-"+projectID)
}

// ErrStateInUse is the Windows staging refusal after a full retry window.
var ErrStateInUse = errors.New("destroy: a file under .teamup is in use; close the apps using this project and try again")

// Execute removes only targets that still match the preview. The caller must
// have stopped the project server through its normal graceful lifecycle first.
// Connector changes happen before project state; the binding is retained until
// the last state-file step so an interrupted cleanup remains diagnosable.
func Execute(ctx context.Context, planned Plan) error {
	return ExecuteWithStop(ctx, planned, nil)
}

// ExecuteWithStop runs an optional normal server shutdown before the deletion
// locks, while holding the Windows Web UI exclusion lock.
func ExecuteWithStop(ctx context.Context, planned Plan, stop func(context.Context) error) (returnErr error) {
	if ctx == nil {
		return errors.New("destroy: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if planned.Root == "" || planned.ProjectID == "" {
		return errors.New("destroy: empty plan")
	}
	var lockDir string
	removed := false
	defer func() {
		if removed {
			returnErr = errors.Join(returnErr, removeProjectLocks(lockDir, len(planned.RetainedLocks) != 0))
		}
	}()
	unlockWebUI, err := acquireWebUILock(planned)
	if err != nil {
		return err
	}
	defer unlockWebUI()
	if stop != nil {
		if err := stop(ctx); err != nil {
			return err
		}
	}
	lockDir, err = localruntime.PrepareProjectLocks(planned.Root, planned.ProjectID)
	if err != nil {
		return fmt.Errorf("destroy: project lock directory: %w", err)
	}
	if err := ensureRuntimeDirectory(lockDir); err != nil {
		return fmt.Errorf("destroy: runtime directory: %w", err)
	}
	// Acquisition precedes lifecycle and toolchain locking throughout the
	// installer. Wait for an active download/unpack/install before rebuilding
	// the inventory or deleting its stage.
	acquisitionPath := filepath.Join(lockDir, "acquisition.lock")
	acquisition, err := localruntime.AcquireLifecycleLock(ctx, acquisitionPath)
	if err != nil {
		return fmt.Errorf("destroy: acquisition lock: %w", err)
	}
	defer acquisition.Release()
	lock, err := localruntime.AcquireLifecycleLock(ctx, filepath.Join(lockDir, "lifecycle.lock"))
	if err != nil {
		return fmt.Errorf("destroy: lifecycle lock: %w", err)
	}
	defer lock.Release()
	toolchainUnlock, err := acquireToolchainLock(ctx, filepath.Join(lockDir, "toolchain.lock"))
	if err != nil {
		return fmt.Errorf("destroy: toolchain lock: %w", err)
	}
	defer toolchainUnlock()
	unlockBackup, err := acquireBackupLock(ctx, filepath.Join(lockDir, "backup.lock"))
	if err != nil {
		return fmt.Errorf("destroy: backup lock: %w", err)
	}
	defer unlockBackup()
	current, err := Preview(ctx, planned.Root)
	if err != nil {
		return err
	}
	if current.ProjectID != planned.ProjectID || !sameInventory(planned, current) {
		return errors.New("destroy: project files changed after preview; preview again")
	}
	if current.RequiresStop {
		return errors.New("destroy: runtime descriptor remains; stop the server normally before destroying")
	}
	if err := current.applyConnectors(); err != nil {
		return fmt.Errorf("destroy: connector cleanup: %w", err)
	}
	// Recheck the immutable project inventory immediately before deleting it.
	// Connector edits are outside .teamup and do not affect this comparison.
	check, err := Preview(ctx, planned.Root)
	if err != nil {
		return err
	}
	if !sameStateInventory(current, check) || check.RequiresStop {
		return errors.New("destroy: project state changed during connector cleanup")
	}
	if err := removeState(ctx, check); err != nil {
		return err
	}
	removed = true
	return toolchain.RetireCoreCopies(planned.ProjectID)
}

func sameInventory(before, after Plan) bool {
	if !sameStateInventory(before, after) {
		return false
	}
	return reflect.DeepEqual(before.connector, after.connector)
}

func sameStateInventory(before, after Plan) bool {
	// Normal shutdown removes the whole room-owned staging tree. Allow its
	// disappearance between the running preview and the stopped inventory.
	stagingPath := filepath.Join(after.Root, ".teamup", pluginStagingDir)
	stagingRemoved := before.RequiresStop && !after.RequiresStop && !slices.ContainsFunc(after.Targets, func(target Target) bool {
		return target.Path == stagingPath
	})
	omitStaging := func(rel string, remove bool) bool {
		staging := filepath.FromSlash(pluginStagingDir)
		return remove && (rel == staging || strings.HasPrefix(rel, staging+string(filepath.Separator)))
	}
	filter := func(items []snapshot, removeStaging bool) []snapshot {
		out := make([]snapshot, 0, len(items))
		for _, item := range items {
			rel, _ := filepath.Rel(filepath.Join(before.Root, ".teamup"), item.path)
			if rel != filepath.Join("run", "runtime.json") && rel != filepath.Join("run", "lifecycle.lock") && rel != filepath.Join("run", "acquisition.lock") && rel != filepath.Join("run", "toolchain.lock") && !isSQLiteRuntimeFile(rel) && !omitStaging(rel, removeStaging) {
				out = append(out, item)
			}
		}
		return out
	}
	filterTargets := func(items []Target, removeStaging bool) []Target {
		out := make([]Target, 0, len(items))
		for _, item := range items {
			rel, _ := filepath.Rel(filepath.Join(before.Root, ".teamup"), item.Path)
			if item.Kind != "project_state" || rel == "run" || rel == filepath.Join("run", "lifecycle.lock") || rel == filepath.Join("run", "acquisition.lock") || rel == filepath.Join("run", "toolchain.lock") || isSQLiteSidecar(rel) || omitStaging(rel, removeStaging) {
				continue
			}
			out = append(out, item)
		}
		return out
	}
	return reflect.DeepEqual(before.Retained, after.Retained) &&
		reflect.DeepEqual(before.RetainedLocks, after.RetainedLocks) &&
		reflect.DeepEqual(before.acquisitionStages, after.acquisitionStages) &&
		reflect.DeepEqual(filter(before.snapshots, stagingRemoved), filter(after.snapshots, false)) &&
		reflect.DeepEqual(filterTargets(before.Targets, stagingRemoved), filterTargets(after.Targets, false))
}

func isSQLiteRuntimeFile(rel string) bool {
	return rel == filepath.Join("data", "room.sqlite3") || isSQLiteSidecar(rel)
}

func isSQLiteSidecar(rel string) bool {
	return rel == filepath.Join("data", "room.sqlite3-wal") ||
		rel == filepath.Join("data", "room.sqlite3-shm") ||
		rel == filepath.Join("data", "room.sqlite3-journal")
}

func changedTarget(path string, before, after []byte, remove bool) (Target, bool) {
	if !remove && bytes.Equal(before, after) {
		return Target{}, false
	}
	action := "modify"
	if remove {
		action = "remove"
	}
	return Target{Path: path, Action: action, Kind: "connector"}, true
}

func (plan *Plan) inventory(ctx context.Context) error {
	state := filepath.Join(plan.Root, ".teamup")
	allowedDirs := map[string]bool{".": true, "config": true, "config/plugins": true, "data": true, "data/plugins": true,
		"data/plugins/claude": true, "logs": true, "logs/plugins": true, "logs/connectors": true, "run/dismissed-connector-logs": true, "programs": true, "programs/core": true,
		"programs/plugins": true, "run": true, "run/exchange": true, pluginStagingDir: true}
	allowedFiles := map[string]bool{
		"project.json": true, ".gitignore": true, "config.json": true,
		"toolchain.json": true, "plugin-bundles.json": true, "programs/core/" + toolchain.ProgramName("teamup-core"): true,
		"data/room.sqlite3": true, "data/room.sqlite3-wal": true,
		"data/room.sqlite3-shm": true, "data/room.sqlite3-journal": true,
		"logs/server.log":          true,
		"logs/server.previous.log": true,
		"run/lifecycle.lock":       true,
		"run/acquisition.lock":     true,
		"run/runtime.json":         true,
		"run/toolchain.lock":       true, "run/backup.lock": true,
		"run/update-check.json": true,
	}
	for _, entries := range []map[string]bool{allowedDirs, allowedFiles} {
		for key := range entries {
			if native := filepath.FromSlash(key); native != key {
				delete(entries, key)
				entries[native] = true
			}
		}
	}
	// Configuration, attachments, the worker host store, and room plugin
	// staging each hold only Teamup-owned files.
	for _, owned := range []string{"config", filepath.Join("data", "attachments"), filepath.Join("data", "host"), pluginStagingDir} {
		if err := claimOwnedTree(state, owned, allowedDirs, allowedFiles); err != nil {
			return err
		}
	}
	// Plugin data is project-owned runtime state. Plugins receive only their
	// classified private directory and cannot place user files outside it.
	pluginDataRoot := filepath.Join(state, "data", "plugins")
	if err := filepath.WalkDir(pluginDataRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(state, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			allowedDirs[rel] = true
		} else {
			allowedFiles[rel] = true
		}
		return nil
	}); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("destroy: plugin data ownership: %w", err)
	}
	var pin *toolchain.Document
	if doc, err := toolchain.Read(plan.Root); err == nil {
		pin = &doc
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("destroy: toolchain ownership: %w", err)
	}
	ownedBundles, err := plugininstall.InspectOwnedBundles(plan.Root)
	if err != nil {
		return fmt.Errorf("destroy: managed plugin ownership: %w", err)
	}
	for path := range ownedBundles.Files {
		rel, err := filepath.Rel(state, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("destroy: managed plugin file escapes state: %s", path)
		}
		allowedFiles[rel] = true
	}
	for _, path := range ownedBundles.Directories {
		rel, err := filepath.Rel(state, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("destroy: managed plugin directory escapes state: %s", path)
		}
		allowedDirs[rel] = true
	}
	acquisitionStages, err := packageacquire.InspectStages(state)
	if err != nil {
		return fmt.Errorf("destroy: acquisition stage ownership: %w", err)
	}
	plan.acquisitionStages = acquisitionStages
	for _, path := range acquisitionStages.Files {
		rel, _ := filepath.Rel(state, path)
		allowedFiles[rel] = true
	}
	for _, path := range acquisitionStages.Directories {
		rel, _ := filepath.Rel(state, path)
		allowedDirs[rel] = true
	}
	ownedConfig, err := plugininstall.InspectOwnedConfig(plan.Root)
	if err != nil {
		return fmt.Errorf("destroy: plugin config ownership: %w", err)
	}
	for path := range ownedConfig.Files {
		rel, err := filepath.Rel(state, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("destroy: plugin config file escapes state: %s", path)
		}
		allowedFiles[rel] = true
	}
	for _, path := range ownedConfig.Directories {
		rel, err := filepath.Rel(state, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("destroy: plugin config directory escapes state: %s", path)
		}
		allowedDirs[rel] = true
	}
	if pin != nil {
		for id, selected := range pin.Plugins {
			manifestPath := filepath.Join(plan.Root, selected.Manifest)
			var matched bool
			for _, bundle := range ownedBundles.Bundles {
				if bundle.ManifestPath != manifestPath {
					continue
				}
				if bundle.PluginID != id || bundle.Version != selected.Version ||
					ownedBundles.Files[bundle.ManifestPath] != selected.ManifestSHA256 ||
					ownedBundles.Files[bundle.ExecutablePath] != selected.ExecutableSHA256 {
					return fmt.Errorf("destroy: selected plugin %s does not match managed ownership ledger", id)
				}
				matched = true
				break
			}
			if !matched {
				return fmt.Errorf("destroy: selected plugin %s has no managed ownership ledger entry", id)
			}
		}
	}
	var files, dirs []string
	err = filepath.WalkDir(state, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(state, path)
		if err != nil {
			return err
		}
		// Decision: keep an unrecognized entry and report it instead of
		// refusing to destroy. Serves: destroy never deletes what Teamup does
		// not own, and a stray file (such as a manual backup) no longer
		// blocks it. Evidence: the owner's backup folders under .teamup
		// stopped even the preview. Alternative: delete everything under
		// .teamup, which removes files Teamup never wrote. Cost: .teamup
		// survives with the kept entries and its ignore file. Recognized
		// names that are unsafe (symlinks, wrong owner) still stop destroy.
		// Classify by name first: a recognized name must have its expected
		// type, so owned state replaced by another type stops destroy.
		knownDir := allowedDirs[rel]
		knownFile := allowedFiles[rel] || ownedLog(rel) ||
			filepath.Dir(rel) == filepath.Join("run", "dismissed-connector-logs") && strings.HasPrefix(filepath.Base(rel), "mem_")
		if !knownDir && !knownFile {
			plan.Retained = append(plan.Retained, path)
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if knownDir != entry.IsDir() {
			return fmt.Errorf("unexpected type for Teamup state %s", path)
		}
		if entry.IsDir() {
			if err := ownedDirectory(path); err != nil {
				return fmt.Errorf("unsafe directory %s: %w", path, err)
			}
			dirs = append(dirs, path)
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		snap, err := snapshotPath(path, info)
		if err != nil {
			return fmt.Errorf("unsafe file %s: %w", path, err)
		}
		if rel == ".gitignore" {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !bytes.Equal(data, []byte("*\n")) {
				plan.Retained = append(plan.Retained, path)
				return nil
			}
		}
		if rel == filepath.Join("run", "runtime.json") {
			plan.RequiresStop = true
			plan.Targets = append(plan.Targets, Target{Path: path, Action: "stop", Kind: "runtime"})
		} else {
			files = append(files, path)
		}
		plan.snapshots = append(plan.snapshots, snap)
		return nil
	})
	if err != nil {
		return fmt.Errorf("destroy: state inventory: %w", err)
	}
	if pin != nil {
		corePath := filepath.Join(state, "programs", "core", toolchain.ProgramName("teamup-core"))
		if hash := fileHash(plan.snapshots, corePath); hash != "" && hash != pin.Core.ExecutableSHA256 {
			return errors.New("destroy: selected core executable does not match toolchain")
		}
	} else if fileHash(plan.snapshots, filepath.Join(state, "programs", "core", toolchain.ProgramName("teamup-core"))) != "" {
		return errors.New("destroy: installed core has no toolchain ownership record")
	}
	// Core replacement artifacts still require installer recovery. The only
	// acquisition stages included above are those with verified safe shape.
	sort.Strings(files)
	sort.Slice(dirs, func(i, j int) bool {
		if dirs[i] == state {
			return false
		}
		if dirs[j] == state {
			return true
		}
		depthI, depthJ := strings.Count(dirs[i], string(filepath.Separator)), strings.Count(dirs[j], string(filepath.Separator))
		if depthI != depthJ {
			return depthI > depthJ
		}
		return dirs[i] < dirs[j]
	})
	// A kept entry keeps every directory above it, and the ignore file keeps
	// it out of version control.
	kept := map[string]bool{}
	for _, path := range plan.Retained {
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			kept[dir] = true
			if dir == state {
				break
			}
		}
	}
	if len(plan.Retained) > 0 {
		kept[filepath.Join(state, ".gitignore")] = true
	}
	bindingPath := filepath.Join(state, "project.json")
	toolchainPath := filepath.Join(state, "toolchain.json")
	toolchainLockPath := filepath.Join(state, "run", "toolchain.lock")
	ledgerPath := filepath.Join(state, "plugin-bundles.json")
	lockPath := filepath.Join(state, "run", "lifecycle.lock")
	acquisitionLockPath := filepath.Join(state, "run", "acquisition.lock")
	for _, path := range files {
		if path != bindingPath && path != toolchainPath && path != toolchainLockPath && path != ledgerPath && path != lockPath && path != acquisitionLockPath && !kept[path] {
			plan.Targets = append(plan.Targets, Target{Path: path, Action: "remove", Kind: "project_state"})
		}
	}
	runPath := filepath.Join(state, "run")
	for _, path := range dirs {
		if path != state && path != runPath && !kept[path] {
			plan.Targets = append(plan.Targets, Target{Path: path, Action: "remove", Kind: "project_state"})
		}
	}
	if fileHash(plan.snapshots, toolchainPath) != "" {
		plan.Targets = append(plan.Targets, Target{Path: toolchainPath, Action: "remove", Kind: "project_state"})
	}
	if fileHash(plan.snapshots, ledgerPath) != "" {
		plan.Targets = append(plan.Targets, Target{Path: ledgerPath, Action: "remove", Kind: "project_state"})
	}
	plan.Targets = append(plan.Targets, Target{Path: tombstonePath(plan.Root, plan.ProjectID), Action: "stage", Kind: "runtime"})
	if fileHash(plan.snapshots, toolchainLockPath) != "" {
		plan.Targets = append(plan.Targets, Target{Path: toolchainLockPath, Action: "remove", Kind: "project_state"})
	}
	if fileHash(plan.snapshots, lockPath) != "" {
		plan.Targets = append(plan.Targets, Target{Path: lockPath, Action: "remove", Kind: "project_state"})
	}
	if fileHash(plan.snapshots, acquisitionLockPath) != "" {
		plan.Targets = append(plan.Targets, Target{Path: acquisitionLockPath, Action: "remove", Kind: "project_state"})
	}
	for _, path := range dirs {
		if path == runPath && !kept[path] {
			plan.Targets = append(plan.Targets, Target{Path: path, Action: "remove", Kind: "project_state"})
		}
	}
	plan.Targets = append(plan.Targets, Target{Path: bindingPath, Action: "remove", Kind: "project_state"})
	if len(plan.Retained) > 0 {
		plan.Targets = append(plan.Targets, Target{Path: state, Action: "keep", Kind: "project_state"})
	} else {
		plan.Targets = append(plan.Targets, Target{Path: state, Action: "remove", Kind: "project_state"})
	}
	return nil
}

func fileHash(snapshots []snapshot, path string) string {
	for _, item := range snapshots {
		if item.path == path {
			return item.hash
		}
	}
	return ""
}

func removeState(ctx context.Context, plan Plan) (returnErr error) {
	state := filepath.Join(plan.Root, ".teamup")
	tombstone := tombstonePath(plan.Root, plan.ProjectID)
	bindingBytes, err := os.ReadFile(filepath.Join(state, "project.json"))
	if err != nil {
		return fmt.Errorf("destroy: preserve binding for rollback: %w", err)
	}
	ledgerBytes, ledgerErr := os.ReadFile(filepath.Join(state, "plugin-bundles.json"))
	if ledgerErr != nil && !errors.Is(ledgerErr, os.ErrNotExist) {
		return fmt.Errorf("destroy: preserve plugin ownership ledger for rollback: %w", ledgerErr)
	}
	staged := false
	defer func() {
		if returnErr == nil || !staged {
			return
		}
		if ledgerErr == nil {
			ledgerPath := filepath.Join(tombstone, "plugin-bundles.json")
			if _, err := os.Lstat(ledgerPath); errors.Is(err, os.ErrNotExist) {
				if err := os.WriteFile(ledgerPath, ledgerBytes, 0o600); err != nil {
					returnErr = errors.Join(returnErr, fmt.Errorf("destroy: restore plugin ownership ledger in %s: %w", tombstone, err))
				}
			}
		}
		bindingPath := filepath.Join(tombstone, "project.json")
		if _, err := os.Lstat(bindingPath); errors.Is(err, os.ErrNotExist) {
			if err := os.WriteFile(bindingPath, bindingBytes, 0o600); err != nil {
				returnErr = errors.Join(returnErr, fmt.Errorf("destroy: restore project binding in %s: %w", tombstone, err))
			}
		}
		if err := localruntime.RenameExclusive(tombstone, state); err != nil && !errors.Is(err, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, fmt.Errorf("destroy: restore interrupted state from %s: %w", tombstone, err))
		}
	}()
	stage := func() error {
		if err := stageStateDirectory(ctx, state, tombstone); err != nil {
			return err
		}
		staged = true
		return nil
	}
	// On Windows, fail a blocked rename before removing any project data.
	if runtime.GOOS == "windows" {
		if err := stage(); err != nil {
			return err
		}
	}
	// The inventory order has ordinary files, deepest directories, the
	// plugin ownership ledger, then an atomic stage before removing locks,
	// binding, and the .teamup directory.
	for _, target := range plan.Targets {
		if target.Action == "stage" && target.Kind == "runtime" {
			if !staged {
				if err := stage(); err != nil {
					return err
				}
			}
			continue
		}
		if target.Kind != "project_state" || target.Action == "keep" {
			continue
		}
		rel, err := filepath.Rel(state, target.Path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("destroy: target escaped state directory: %s", target.Path)
		}
		path := target.Path
		if staged {
			path = filepath.Join(tombstone, rel)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("destroy: target changed %s: %w", target.Path, err)
		}
		if info.IsDir() {
			if err := ownedDirectory(path); err != nil {
				return fmt.Errorf("destroy: target changed %s: %w", target.Path, err)
			}
			if plan.acquisitionStages.HasDirectory(target.Path) {
				if err := plan.acquisitionStages.VerifyDirectory(target.Path, path); err != nil {
					return fmt.Errorf("destroy: target changed %s: %w", target.Path, err)
				}
			}
		} else {
			got, err := snapshotPath(path, info)
			if err != nil {
				return fmt.Errorf("destroy: target changed %s: %w", target.Path, err)
			}
			expected := findSnapshot(plan.snapshots, target.Path)
			expected.path = path
			if !reflect.DeepEqual(got, expected) {
				return fmt.Errorf("destroy: target changed %s", target.Path)
			}
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("destroy: remove %s: %w", target.Path, err)
		}
	}
	if !staged {
		return errors.New("destroy: state directory was not staged")
	}
	if len(plan.Retained) > 0 {
		// Only the kept entries remain; they return to .teamup.
		if err := localruntime.RenameExclusive(tombstone, state); err != nil {
			return fmt.Errorf("destroy: return kept entries to %s: %w", state, err)
		}
		return nil
	}
	if _, err := os.Lstat(tombstone); !errors.Is(err, os.ErrNotExist) {
		return errors.New("destroy: staged state directory remains")
	}
	return nil
}

func findSnapshot(items []snapshot, path string) snapshot {
	for _, item := range items {
		if item.path == path {
			return item
		}
	}
	return snapshot{}
}

// claimOwnedTree marks every entry under .teamup/<folder> as Teamup's own.
func claimOwnedTree(state, folder string, dirs, files map[string]bool) error {
	err := filepath.WalkDir(filepath.Join(state, folder), func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(state, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			dirs[rel] = true
		} else {
			files[rel] = true
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("destroy: %s folder ownership: %w", folder, err)
	}
	return nil
}

func ownedLog(rel string) bool {
	base := filepath.Base(rel)
	directory := filepath.Dir(rel)
	if directory == filepath.Join("logs", "plugins") {
		id, trace := traceLogID(base)
		return plugins.IsServiceLogFile(base) || trace && plugins.ValidatePluginID(id) == nil
	}
	if rotated, ok := logrotate.IsRotation(base); ok {
		base = rotated
	}
	if directory == "logs" {
		return base == "server.log"
	}
	if directory != filepath.Join("logs", "connectors") {
		return false
	}
	if strings.HasSuffix(base, ".log") {
		return base == "unattached.log" || strings.HasPrefix(base, "mem_")
	}
	id, trace := traceLogID(base)
	return trace && identity.Validate(id, "mem") == nil
}

func traceLogID(name string) (string, bool) {
	index := strings.LastIndex(name, ".trace")
	if index < 0 {
		return "", false
	}
	id, suffix := name[:index], name[index+len(".trace"):]
	if suffix == "" {
		return id, true
	}
	number, rotated := strings.CutPrefix(suffix, ".")
	n, err := strconv.Atoi(number)
	return id, rotated && err == nil && n > 0 && strconv.Itoa(n) == number
}
