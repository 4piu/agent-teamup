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
	"runtime"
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
		"receipt", "bundle-stage", "bundle-truncated", "bundle-published", "config-temporary",
		"before-selection",
	} {
		t.Run(cut, func(t *testing.T) {
			root := testProject(t)
			bundle := testBundle(t, "1.0.0")
			writeDefaultsFile(t, bundle, `{"greeting":"packaged"}`)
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
			if err != nil || !exists || len(ledger.Bundles) != 1 {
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
			if cut == "config-temporary" {
				temporary := filepath.Join(filepath.Dir(pluginConfigFile(root)), ".fixture.service.json.installing")
				if data, err := os.ReadFile(temporary); err != nil || string(data) != `{"greeting":"half` {
					t.Fatalf("partial plugin file missing: %q, %v", data, err)
				}
				if _, err := os.Lstat(pluginConfigFile(root)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("plugin file published at the temporary cut: %v", err)
				}
			}
			if cut == "before-selection" {
				if data, err := os.ReadFile(pluginConfigFile(root)); err != nil || string(data) != `{"greeting":"packaged"}` {
					t.Fatalf("published plugin file missing before selection: %q, %v", data, err)
				}
			}
			document, err := toolchain.Read(root)
			if err != nil || len(document.Plugins) != 0 {
				t.Fatalf("selection committed at %s cut: %#v, %v", cut, document.Plugins, err)
			}
			if cut == "bundle-truncated" {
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
			if cut == "bundle-published" || cut == "config-temporary" || cut == "before-selection" {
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
			for _, stage := range []string{bundleStagePath(root, receipt)} {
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
			if data, err := os.ReadFile(pluginConfigFile(root)); err != nil || string(data) != `{"greeting":"packaged"}` {
				t.Fatalf("plugin file was not completely written: %q, %v", data, err)
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(pluginConfigFile(root)), ".fixture.service.json.installing")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the installer's temporary file remains: %v", err)
			}
		})
	}
}

func TestInstallRecoversSharedPublicationStage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix permission bits")
	}
	for _, shared := range []struct {
		name string
		path string
		mode os.FileMode
	}{
		{"directory", ".", 0o775},
		{"manifest", "manifest.json", 0o664},
		{"executable", toolchain.ProgramName("fixture-service"), 0o775},
	} {
		t.Run(shared.name, func(t *testing.T) {
			root := testProject(t)
			source := testBundle(t, "1.0.0")
			receipt, err := testReceipt(source)
			if err != nil {
				t.Fatal(err)
			}
			ledger := newLedger()
			key := bundleKey(receipt)
			ledger.Bundles[key] = receipt
			if err := writeLedger(root, ledger); err != nil {
				t.Fatal(err)
			}
			stage := bundleStagePath(root, receipt)
			if err := os.MkdirAll(stage, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := copyBundle(context.Background(), source, stage, receipt.Executable); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(stage, shared.path), shared.mode); err != nil {
				t.Fatal(err)
			}
			installed, err := InstallLocal(context.Background(), root, source)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(installed.ManifestPath); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("recovered stage remains: %v", err)
			}
		})
	}
}

func TestInstallPreservesExecutableManifestFingerprint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix permission bits")
	}
	root := testProject(t)
	source := testBundle(t, "1.0.0")
	if err := os.Chmod(filepath.Join(source, "manifest.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	installed, err := InstallLocal(t.Context(), root, source)
	if err != nil {
		t.Fatal(err)
	}
	// This is the fingerprint recorded for this fixture by the installer.
	const installedDigest = "5c51dcd19a0112f0cbacd45ef29d0159d8d12dae6cf3cd23f54d34de5f253207"
	if installed.Digest != installedDigest {
		t.Fatalf("installed digest = %s, want %s", installed.Digest, installedDigest)
	}
	info, err := os.Stat(installed.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o500 {
		t.Fatalf("published manifest mode = %04o, want 0500", info.Mode().Perm())
	}
	inventory, err := InspectOwnedBundles(root)
	if err != nil || len(inventory.Bundles) != 1 || inventory.Bundles[0].Digest != installedDigest {
		t.Fatalf("installed bundle inventory = %#v, %v", inventory, err)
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
	case "config-temporary", "before-selection":
		publishCrashBundle(t, root, source, receipt)
		if cut == "before-selection" {
			if err := installConfigDefaults(context.Background(), root, filepath.Join(root, ".teamup", bundleKey(receipt)), receipt); err != nil {
				t.Fatal(err)
			}
			break
		}
		folder := filepath.Dir(pluginConfigFile(root))
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		writeSyncedCrashFile(t, filepath.Join(folder, ".fixture.service.json.installing"), []byte(`{"greeting":"half`), 0o600)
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
	executableSHA, err := toolchain.SHA256File(filepath.Join(source, toolchain.ProgramName("fixture-service")))
	if err != nil {
		return bundleReceipt{}, err
	}
	return receiptFromBundle(source, false, "fixture.service", "1.0.0", digest, manifestSHA, toolchain.ProgramName("fixture-service"), executableSHA)
}
