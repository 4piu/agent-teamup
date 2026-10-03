package plugininstall

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/toolchain"
)

const crashHelperEnv = "TEAMUP_PLUGININSTALL_CRASH_HELPER"

// TestInstallRecoversDurablePublicationCutsAfterSIGKILL uses a test-only child
// process to leave durable cuts that InstallBundle can leave. No production
// fault switch is involved.
func TestInstallRecoversDurablePublicationCutsAfterSIGKILL(t *testing.T) {
	for _, cut := range []string{
		"receipt", "bundle-stage", "bundle-truncated", "bundle-published", "config-stage",
		"candidate-published", "active-stage", "before-selection",
	} {
		t.Run(cut, func(t *testing.T) {
			root := testProject(t)
			bundle := testBundle(t, "1.0.0")
			writeTestDefaults(t, bundle, "packaged")
			if err := os.WriteFile(filepath.Join(bundle, "config-defaults", "other.json"), []byte("second"), 0o600); err != nil {
				t.Fatal(err)
			}
			var preexistingActive string
			if cut == "bundle-truncated" {
				preexistingActive = filepath.Join(root, ".teamup", "plugin-config", "fixture.service", "active", "user.json")
				if err := os.MkdirAll(filepath.Dir(preexistingActive), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(preexistingActive, []byte("user-modified"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			command := exec.Command(os.Args[0], "-test.run=^TestPluginInstallCrashHelper$")
			command.Env = append(os.Environ(), crashHelperEnv+"=1", "TEAMUP_PLUGININSTALL_ROOT="+root,
				"TEAMUP_PLUGININSTALL_SOURCE="+bundle, "TEAMUP_PLUGININSTALL_CUT="+cut)
			stdout, err := command.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			command.Stderr = os.Stderr
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(stdout).ReadString('\n')
			if err != nil || line != "ownership-and-cut-durable\n" {
				_ = command.Process.Kill()
				_ = command.Wait()
				t.Fatalf("crash helper readiness = %q, %v", line, err)
			}
			if err := command.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := command.Wait(); err == nil {
				t.Fatal("SIGKILL helper exited successfully")
			}

			ledger, exists, err := readLedger(root)
			owner := ledger.ConfigOwners["fixture.service"]
			if err != nil || !exists || len(ledger.Bundles) != 1 || cut != "bundle-truncated" && owner.Active == "" {
				t.Fatalf("durable pre-publication ownership = %#v, %v, %v", ledger, exists, err)
			}
			var receipt bundleReceipt
			for _, recorded := range ledger.Bundles {
				receipt = recorded
			}
			if cut == "bundle-stage" || cut == "bundle-truncated" {
				if _, err := os.Stat(filepath.Join(bundleStagePath(root, receipt), "LICENSE")); err != nil {
					t.Fatalf("partial bundle stage missing: %v", err)
				}
			}
			if cut == "config-stage" {
				stage := configCandidateStagePath(root, receipt)
				if _, err := os.Stat(filepath.Join(stage, "nested", "settings.json")); err != nil {
					t.Fatalf("partial candidate missing: %v", err)
				}
				if _, err := os.Lstat(filepath.Join(stage, "other.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("crash cut copied unexpected second file: %v", err)
				}
			}
			if cut == "candidate-published" || cut == "active-stage" {
				candidate := configCandidatePath(root, receipt)
				if _, err := os.Stat(filepath.Join(candidate, "other.json")); err != nil {
					t.Fatalf("published candidate missing: %v", err)
				}
				if _, err := os.Lstat(filepath.Join(root, ".teamup", "plugin-config", receipt.PluginID, "active")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("active config published at %s cut: %v", cut, err)
				}
			}
			if cut == "active-stage" {
				stage := configActiveStagePath(root, receipt)
				if _, err := os.Stat(filepath.Join(stage, "nested", "settings.json")); err != nil {
					t.Fatalf("partial active stage missing: %v", err)
				}
				if _, err := os.Lstat(filepath.Join(stage, "other.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("active-stage cut copied unexpected second file: %v", err)
				}
			}
			if cut == "before-selection" {
				active := filepath.Join(root, ".teamup", "plugin-config", receipt.PluginID, "active")
				if _, err := os.Stat(filepath.Join(active, "other.json")); err != nil {
					t.Fatalf("published active config missing before selection: %v", err)
				}
			}
			document, err := toolchain.Read(root)
			if err != nil || len(document.Plugins) != 0 {
				t.Fatalf("selection committed at %s cut: %#v, %v", cut, document.Plugins, err)
			}
			if cut == "bundle-truncated" {
				if _, owned := ledger.ConfigOwners["fixture.service"]; owned {
					t.Fatal("preexisting active config was claimed before publication")
				}
				if _, err := InstallLocal(context.Background(), root, bundle); err == nil || !strings.Contains(err.Error(), "file content changed: LICENSE") {
					t.Fatalf("truncated stage did not produce precise retention diagnostic: %v", err)
				}
				if data, err := os.ReadFile(filepath.Join(bundleStagePath(root, receipt), "LICENSE")); err != nil || string(data) != "fixture" {
					t.Fatalf("truncated stage was changed: %q, %v", data, err)
				}
				if data, err := os.ReadFile(preexistingActive); err != nil || string(data) != "user-modified" {
					t.Fatalf("preexisting active config was changed: %q, %v", data, err)
				}
				document, err = toolchain.Read(root)
				if err != nil || len(document.Plugins) != 0 {
					t.Fatalf("failed recovery selected a plugin: %#v, %v", document.Plugins, err)
				}
				return
			}
			bundles, err := InspectOwnedBundles(root)
			wantBundles := 0
			if cut == "bundle-published" || cut == "config-stage" || cut == "candidate-published" || cut == "active-stage" || cut == "before-selection" {
				wantBundles = 1
			}
			if err != nil || len(bundles.Bundles) != wantBundles {
				t.Fatalf("usable bundles at %s cut = %#v, %v", cut, bundles.Bundles, err)
			}
			if _, err := InspectOwnedConfig(root); err != nil {
				t.Fatalf("receipt-owned config at %s cut not inspectable: %v", cut, err)
			}

			installed, err := InstallLocal(context.Background(), root, bundle)
			if err != nil {
				t.Fatalf("recover %s and install: %v", cut, err)
			}
			for _, stage := range []string{bundleStagePath(root, receipt), configCandidateStagePath(root, receipt), configActiveStagePath(root, receipt)} {
				if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("recovered stage remains at %s: %v", stage, err)
				}
			}
			if _, err := os.Stat(installed.ManifestPath); err != nil {
				t.Fatalf("published bundle missing: %v", err)
			}
			ledger, _, err = readLedger(root)
			if err != nil || !reflect.DeepEqual(ledger.Bundles[bundleKey(receipt)], receipt) {
				t.Fatalf("recovery changed receipt: %#v, %v", ledger.Bundles, err)
			}
			active := filepath.Join(root, ".teamup", ledger.ConfigOwners["fixture.service"].Active)
			if _, err := os.Stat(filepath.Join(active, "other.json")); err != nil {
				t.Fatalf("active config was not completely initialized: %v", err)
			}
		})
	}
}

func TestPluginInstallCrashHelper(t *testing.T) {
	if os.Getenv(crashHelperEnv) != "1" {
		t.Skip("test-only crash helper")
	}
	root, source := os.Getenv("TEAMUP_PLUGININSTALL_ROOT"), os.Getenv("TEAMUP_PLUGININSTALL_SOURCE")
	receipt, err := testReceipt(source)
	if err != nil {
		t.Fatal(err)
	}
	ledger := newLedger()
	ledger.Bundles[bundleKey(receipt)] = receipt
	active := filepath.Join(root, ".teamup", "plugin-config", receipt.PluginID, "active")
	if _, err := os.Lstat(active); errors.Is(err, os.ErrNotExist) {
		ledger.ConfigOwners[receipt.PluginID] = configOwnership{Active: filepath.Join("plugin-config", receipt.PluginID, "active")}
	} else if err != nil {
		t.Fatal(err)
	}
	if err := writeLedger(root, ledger); err != nil {
		t.Fatal(err)
	}
	switch cut := os.Getenv("TEAMUP_PLUGININSTALL_CUT"); cut {
	case "receipt":
	case "bundle-stage":
		stage := bundleStagePath(root, receipt)
		if err := os.MkdirAll(stage, 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(source, "LICENSE"))
		if err != nil {
			t.Fatal(err)
		}
		writeSyncedCrashFile(t, filepath.Join(stage, "LICENSE"), data, 0o600)
	case "bundle-truncated":
		stage := bundleStagePath(root, receipt)
		if err := os.MkdirAll(stage, 0o700); err != nil {
			t.Fatal(err)
		}
		writeSyncedCrashFile(t, filepath.Join(stage, "LICENSE"), []byte("fixture"), 0o600)
	case "bundle-published":
		publishCrashBundle(t, root, source, receipt)
	case "config-stage", "candidate-published", "active-stage", "before-selection":
		publishCrashBundle(t, root, source, receipt)
		if cut == "before-selection" {
			if err := installConfigDefaults(context.Background(), root, filepath.Join(root, ".teamup", bundleKey(receipt)), receipt); err != nil {
				t.Fatal(err)
			}
			break
		}
		if cut == "config-stage" {
			writePartialConfigStage(t, root, filepath.Join(root, ".teamup", bundleKey(receipt)), receipt)
			break
		}
		publishCrashCandidate(t, root, receipt)
		if cut == "active-stage" {
			writePartialActiveStage(t, root, receipt)
		}
	default:
		t.Fatalf("unknown crash cut %q", cut)
	}
	if _, err := fmt.Fprintln(os.Stdout, "ownership-and-cut-durable"); err != nil {
		t.Fatal(err)
	}
	for {
		time.Sleep(time.Hour)
	}
}

func writePartialConfigStage(t *testing.T, root, source string, receipt bundleReceipt) {
	t.Helper()
	stage := configCandidateStagePath(root, receipt)
	if err := os.MkdirAll(filepath.Join(stage, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(source, "config-defaults", "nested", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeSyncedCrashFile(t, filepath.Join(stage, "nested", "settings.json"), data, 0o400)
	if err := errors.Join(syncDirectory(filepath.Join(stage, "nested")), syncDirectory(stage)); err != nil {
		t.Fatal(err)
	}
}

func publishCrashCandidate(t *testing.T, root string, receipt bundleReceipt) {
	t.Helper()
	bundle := filepath.Join(root, ".teamup", bundleKey(receipt))
	stage := configCandidateStagePath(root, receipt)
	candidate := configCandidatePath(root, receipt)
	if err := os.MkdirAll(filepath.Dir(stage), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := copyConfigTree(context.Background(), filepath.Join(bundle, "config-defaults"), stage, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage, candidate); err != nil {
		t.Fatal(err)
	}
	if err := syncDirectory(filepath.Dir(candidate)); err != nil {
		t.Fatal(err)
	}
}

func writePartialActiveStage(t *testing.T, root string, receipt bundleReceipt) {
	t.Helper()
	candidate := configCandidatePath(root, receipt)
	stage := configActiveStagePath(root, receipt)
	if err := os.MkdirAll(filepath.Join(stage, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(candidate, "nested", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeSyncedCrashFile(t, filepath.Join(stage, "nested", "settings.json"), data, 0o600)
	if err := errors.Join(syncDirectory(filepath.Join(stage, "nested")), syncDirectory(stage)); err != nil {
		t.Fatal(err)
	}
}

func publishCrashBundle(t *testing.T, root, source string, receipt bundleReceipt) {
	t.Helper()
	final := filepath.Join(root, ".teamup", bundleKey(receipt))
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		t.Fatal(err)
	}
	stage := bundleStagePath(root, receipt)
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := copyBundle(context.Background(), source, stage, receipt.Executable); err != nil {
		t.Fatal(err)
	}
	if err := makeReadOnly(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage, final); err != nil {
		t.Fatal(err)
	}
	if err := syncDirectory(filepath.Dir(final)); err != nil {
		t.Fatal(err)
	}
}

func writeSyncedCrashFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		t.Fatal(err)
	}
}

func testReceipt(source string) (bundleReceipt, error) {
	digest, err := toolchain.BundleDigest(source)
	if err != nil {
		return bundleReceipt{}, err
	}
	manifestSHA, err := toolchain.SHA256File(filepath.Join(source, "manifest.json"))
	if err != nil {
		return bundleReceipt{}, err
	}
	executableSHA, err := toolchain.SHA256File(filepath.Join(source, "fixture-service"))
	if err != nil {
		return bundleReceipt{}, err
	}
	return receiptFromBundle(source, "fixture.service", "1.0.0", digest, manifestSHA, "fixture-service", executableSHA)
}
