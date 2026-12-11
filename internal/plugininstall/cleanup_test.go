package plugininstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestCleanupSupersededPreservesSelectionAndThePluginFile(t *testing.T) {
	root := testProject(t)
	first := testBundle(t, "1.0.0")
	writeDefaultsFile(t, first, `{"greeting":"one"}`)
	old, err := InstallLocal(context.Background(), root, first)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pluginConfigFile(root), []byte(`{"greeting":"user edit"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	second := testBundle(t, "2.0.0")
	writeDefaultsFile(t, second, `{"greeting":"two"}`)
	selected, err := InstallLocal(context.Background(), root, second)
	if err != nil {
		t.Fatal(err)
	}
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || result.Deferred != "" || len(result.Problems) != 0 || len(result.Removed) != 1 {
		t.Fatalf("cleanup = %#v, %v", result, err)
	}
	if _, err := os.Lstat(old.ManifestPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old manifest still exists: %v", err)
	}
	if _, err := os.Stat(selected.ManifestPath); err != nil {
		t.Fatalf("selected manifest removed: %v", err)
	}
	if data, err := os.ReadFile(pluginConfigFile(root)); err != nil || string(data) != `{"greeting":"user edit"}` {
		t.Fatalf("plugin file changed: %q, %v", data, err)
	}
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("bundle inventory: %v", err)
	}
	if _, err := InspectOwnedConfig(root); err != nil {
		t.Fatalf("config inventory: %v", err)
	}
}

func TestPluginInventoriesAcceptSharedProjectStateDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix permission bits")
	}
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	writeDefaultsFile(t, bundle, `{"greeting":"one"}`)
	if _, err := InstallLocal(t.Context(), root, bundle); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, ".teamup"), 0o775); err != nil {
		t.Fatal(err)
	}
	t.Run("bundles", func(t *testing.T) {
		result, err := InspectOwnedBundles(root)
		if err != nil || len(result.Bundles) != 1 {
			t.Fatalf("bundle inventory = %#v, %v", result, err)
		}
	})
	t.Run("config", func(t *testing.T) {
		if _, err := InspectOwnedConfig(root); err != nil {
			t.Fatal(err)
		}
	})
}

// The plugin's file belongs to the room's configuration folder, which destroy
// owns; removing an unselected bundle never touches it.
func TestCleanupOfAnUnselectedBundleLeavesThePluginFile(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	writeDefaultsFile(t, bundle, `{"greeting":"one"}`)
	installed, err := InstallLocal(context.Background(), root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Update(root, func(document *toolchain.Document) error {
		delete(document.Plugins, "fixture.service")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || len(result.Problems) != 0 || len(result.Removed) != 1 {
		t.Fatalf("cleanup = %#v, %v", result, err)
	}
	if _, err := os.Lstat(installed.ManifestPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unselected bundle remains: %v", err)
	}
	if data, err := os.ReadFile(pluginConfigFile(root)); err != nil || string(data) != `{"greeting":"one"}` {
		t.Fatalf("plugin file = %q, %v", data, err)
	}
	if bundles, err := InspectOwnedBundles(root); err != nil || len(bundles.Bundles) != 0 {
		t.Fatalf("removed bundle reported usable: %#v, %v", bundles.Bundles, err)
	}
}

func TestCleanupNeverClaimsOrRemovesPreexistingActiveConfig(t *testing.T) {
	root := testProject(t)
	active := filepath.Join(root, ".teamup", "plugin-config", "fixture.service", "active")
	if err := os.MkdirAll(active, 0o700); err != nil {
		t.Fatal(err)
	}
	userFile := filepath.Join(active, "user.json")
	if err := os.WriteFile(userFile, []byte("user-owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, testBundle(t, "1.0.0")); err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Update(root, func(document *toolchain.Document) error {
		delete(document.Plugins, "fixture.service")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || len(result.Problems) != 0 || len(result.Removed) != 1 {
		t.Fatalf("cleanup = %#v, %v", result, err)
	}
	if data, err := os.ReadFile(userFile); err != nil || string(data) != "user-owned" {
		t.Fatalf("preexisting active config changed: %q, %v", data, err)
	}
	if _, err := InspectOwnedConfig(root); err == nil || !strings.Contains(err.Error(), "plugin settings folder Teamup didn't create") {
		t.Fatalf("preexisting active config remained falsely owned: %v", err)
	}
}

func TestCleanupSupersededDefersLiveOrUnknownRuntime(t *testing.T) {
	root := testProject(t)
	old, err := InstallLocal(context.Background(), root, testBundle(t, "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, testBundle(t, "2.0.0")); err != nil {
		t.Fatal(err)
	}
	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(root, binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(paths.ProjectRoot, binding.ProjectID, paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	writeCleanupDescriptor(t, paths.DescriptorPath, descriptor)
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || !strings.Contains(result.Deferred, "live") {
		t.Fatalf("live process result = %#v, %v", result, err)
	}
	if _, err := os.Stat(old.ManifestPath); err != nil {
		t.Fatalf("live pin bytes removed: %v", err)
	}
	if err := os.WriteFile(paths.DescriptorPath, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err = CleanupSuperseded(context.Background(), root)
	if err != nil || !strings.Contains(result.Deferred, "descriptor") {
		t.Fatalf("unknown descriptor result = %#v, %v", result, err)
	}
	if _, err := os.Stat(old.ManifestPath); err != nil {
		t.Fatalf("unknown runtime removed bytes: %v", err)
	}
	// A valid descriptor for a PID whose start tick differs proves the
	// previous owner has exited, even if the PID has been reused.
	descriptor.ProcessStartTicks++
	writeCleanupDescriptor(t, paths.DescriptorPath, descriptor)
	result, err = CleanupSuperseded(context.Background(), root)
	if err != nil || len(result.Removed) != 1 {
		t.Fatalf("stale descriptor cleanup = %#v, %v", result, err)
	}
}

func TestCleanupSupersededNeedsEndpointAbsenceWithMissingDescriptor(t *testing.T) {
	root := testProject(t)
	old, err := InstallLocal(context.Background(), root, testBundle(t, "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, testBundle(t, "2.0.0")); err != nil {
		t.Fatal(err)
	}
	binding, err := project.ReadBinding(filepath.Join(root, ".teamup", "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(root, binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := listenTestEndpoint(binding.ProjectID, paths.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || !strings.Contains(result.Deferred, "endpoint") || len(result.Removed) != 0 {
		t.Fatalf("missing descriptor, live endpoint = %#v, %v", result, err)
	}
	if _, err := os.Stat(old.ManifestPath); err != nil {
		t.Fatalf("old bundle removed while endpoint live: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	result, err = CleanupSuperseded(context.Background(), root)
	if err != nil || result.Deferred != "" || len(result.Removed) != 1 {
		t.Fatalf("endpoint absent after clean down = %#v, %v", result, err)
	}
}

func TestCleanupSupersededPreservesAlteredOwnedFiles(t *testing.T) {
	root := testProject(t)
	old, err := InstallLocal(context.Background(), root, testBundle(t, "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, testBundle(t, "2.0.0")); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.Join(filepath.Dir(old.ManifestPath), "user-added")
	if err := os.WriteFile(unknown, []byte("retain"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || len(result.Removed) != 0 || len(result.Problems) != 1 {
		t.Fatalf("altered bundle cleanup = %#v, %v", result, err)
	}
	if _, err := os.Stat(unknown); err != nil {
		t.Fatalf("user file removed: %v", err)
	}
	if _, err := os.Stat(old.ManifestPath); err != nil {
		t.Fatalf("owned file removed despite unknown sibling: %v", err)
	}
}

func TestCleanupSupersededResumesPartialRemoval(t *testing.T) {
	root := testProject(t)
	old, err := InstallLocal(context.Background(), root, testBundle(t, "1.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallLocal(context.Background(), root, testBundle(t, "2.0.0")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(filepath.Dir(old.ManifestPath), "LICENSE")); err != nil {
		t.Fatal(err)
	}
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || len(result.Removed) != 1 {
		t.Fatalf("partial cleanup = %#v, %v", result, err)
	}
	if _, err := InspectOwnedBundles(root); err != nil {
		t.Fatalf("inventory after cleanup: %v", err)
	}
}

func TestBundleLedgerAllowsRepeatedLocalRebuilds(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	extra := filepath.Join(bundle, "build-id")
	for i := 0; i < 258; i++ {
		if err := os.WriteFile(extra, []byte(fmt.Sprintf("%d", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallLocal(context.Background(), root, bundle); err != nil {
			t.Fatalf("rebuild %d: %v", i, err)
		}
	}
	ledger, _, err := readLedger(root)
	if err != nil || len(ledger.Bundles) != 258 {
		t.Fatalf("ledger count = %d, %v", len(ledger.Bundles), err)
	}
}

func TestCleanupInstallStagesRequiresReceiptAndInspectsAllBeforeRemoval(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	digest, err := toolchain.BundleDigest(bundle)
	if err != nil {
		t.Fatal(err)
	}
	manifestSHA, err := toolchain.SHA256File(filepath.Join(bundle, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	executableSHA, err := toolchain.SHA256File(filepath.Join(bundle, toolchain.ProgramName("fixture-service")))
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := receiptFromBundle(bundle, false, "fixture.service", "1.0.0", digest, manifestSHA, toolchain.ProgramName("fixture-service"), executableSHA)
	if err != nil {
		t.Fatal(err)
	}
	ledger := newLedger()
	ledger.Bundles[bundleKey(receipt)] = receipt
	if err := writeLedger(root, ledger); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, ".teamup", "programs", "plugins")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	abandoned := bundleStagePath(root, receipt)
	if err := os.Mkdir(abandoned, 0o700); err != nil {
		t.Fatal(err)
	}
	license, err := os.ReadFile(filepath.Join(bundle, "LICENSE"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(abandoned, "LICENSE"), license, 0o600); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.Join(store, ".install-unknown")
	if err := os.Mkdir(unknown, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(unknown, "unexpected-link")); err != nil {
		t.Fatal(err)
	}
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || len(result.StagesRemoved) != 0 || len(result.Problems) != 1 {
		t.Fatalf("stage cleanup = %#v, %v", result, err)
	}
	if _, err := os.Lstat(filepath.Join(abandoned, "LICENSE")); err != nil {
		t.Fatalf("proved stage was partially removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(unknown, "unexpected-link")); err != nil {
		t.Fatalf("unexpected stage member removed: %v", err)
	}
	if err := os.Remove(filepath.Join(unknown, "unexpected-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(unknown); err != nil {
		t.Fatal(err)
	}
	result, err = CleanupSuperseded(context.Background(), root)
	if err != nil || len(result.StagesRemoved) != 1 || len(result.Problems) != 0 {
		t.Fatalf("recorded stage recovery = %#v, %v", result, err)
	}
	if _, err := os.Lstat(abandoned); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("proved stage survived: %v", err)
	}
}

func TestCleanupRetainsChangedRecordedStage(t *testing.T) {
	root := testProject(t)
	bundle := testBundle(t, "1.0.0")
	receipt, err := testReceipt(bundle)
	if err != nil {
		t.Fatal(err)
	}
	ledger := newLedger()
	ledger.Bundles[bundleKey(receipt)] = receipt
	if err := writeLedger(root, ledger); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".teamup", "programs", "plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	stage := bundleStagePath(root, receipt)
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	changed := filepath.Join(stage, "LICENSE")
	// This is the byte shape a SIGKILL during io.CopyN can leave. It is also
	// indistinguishable from a later user modification, so recovery retains it.
	if err := os.WriteFile(changed, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || len(result.StagesRemoved) != 0 || len(result.Problems) != 1 || !strings.Contains(result.Problems[0], "content changed") {
		t.Fatalf("changed stage cleanup = %#v, %v", result, err)
	}
	if data, err := os.ReadFile(changed); err != nil || string(data) != "fixture" {
		t.Fatalf("changed stage member removed: %q, %v", data, err)
	}
}

func writeCleanupDescriptor(t *testing.T, path string, descriptor localruntime.Descriptor) {
	t.Helper()
	data, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Ensure cleanup sees the same selected artifact after every successful
// publication, not a plugin-ID-only match.
func TestCleanupSupersededUsesArtifactIdentity(t *testing.T) {
	root := testProject(t)
	first := testBundle(t, "1.0.0")
	one, err := InstallLocal(context.Background(), root, first)
	if err != nil {
		t.Fatal(err)
	}
	second := testBundle(t, "1.0.0")
	if err := os.WriteFile(filepath.Join(second, "build-id"), []byte("different"), 0o600); err != nil {
		t.Fatal(err)
	}
	two, err := InstallLocal(context.Background(), root, second)
	if err != nil {
		t.Fatal(err)
	}
	if one.Digest == two.Digest {
		t.Fatal("fixtures have identical artifact identity")
	}
	result, err := CleanupSuperseded(context.Background(), root)
	if err != nil || len(result.Removed) != 1 {
		t.Fatalf("cleanup = %#v, %v", result, err)
	}
	if _, err := os.Stat(two.ManifestPath); err != nil {
		t.Fatalf("same-plugin selected artifact removed: %v", err)
	}
	if _, err := os.Stat(one.ManifestPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("superseded artifact survived: %v", err)
	}
	doc, err := toolchain.Read(root)
	if err != nil || doc.Plugins["fixture.service"].BundleSHA256 != two.Digest {
		t.Fatalf("selection = %#v, %v", doc.Plugins["fixture.service"], err)
	}
}
