package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/project"
)

func TestCheckEntryProtocolUsesBuildMinimum(t *testing.T) {
	original := management.MinEntryProtocol
	t.Cleanup(func() { management.MinEntryProtocol = original })
	info := management.Info{EntryProtocol: 1, MinEntryProtocol: 1}

	management.MinEntryProtocol = "1"
	if err := checkEntryProtocol(info, "/source"); err != nil {
		t.Fatalf("shipping minimum rejected protocol-1 core: %v", err)
	}

	management.MinEntryProtocol = "2"
	err := checkEntryProtocol(info, "/source")
	if err == nil || !strings.Contains(err.Error(), "older than this teamup command supports") {
		t.Fatalf("override minimum error = %v; want older-core refusal", err)
	}
}

func TestSelfUpdateDoesNotReadCoreEntryMinimum(t *testing.T) {
	original := management.MinEntryProtocol
	t.Cleanup(func() { management.MinEntryProtocol = original })
	management.MinEntryProtocol = "invalid"

	err := run([]string{"self-update"})
	if err == nil || strings.Contains(err.Error(), "MinEntryProtocol") {
		t.Fatalf("self-update error = %v; want entry-local usage handling", err)
	}
}

func TestManagerDispatchesToProjectCore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping manager build and project installation")
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	projectRoot := filepath.Join(root, "project")
	for _, path := range []string{bin, projectRoot} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manager := filepath.Join(bin, "teamup")
	bootstrap := filepath.Join(root, "core-source")
	for path, pkg := range map[string]string{manager: "./cmd/teamup", bootstrap: "./cmd/teamup-core"} {
		command := exec.Command("go", "build", "-o", path, pkg)
		command.Dir = repo
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", pkg, err, output)
		}
	}
	extraEnv := []string{"TEAMUP_INSTALL_CALLER_DIR=/not/a/real/caller"}
	run := func(dir, executable string, args ...string) (string, error) {
		command := exec.Command(executable, args...)
		command.Dir = dir
		command.Env = append(os.Environ(), extraEnv...)
		output, err := command.CombinedOutput()
		return string(output), err
	}
	if output, err := run(projectRoot, manager, "help", "install"); err != nil || !strings.Contains(output, "teamup install") || !strings.Contains(output, "--sha256") {
		t.Fatalf("standalone help: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "install"); err == nil || !strings.Contains(output, "usage: teamup install") {
		t.Fatalf("missing install source: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "init", "."); err != nil {
		t.Fatalf("manager init: %v\n%s", err, output)
	}
	binding, err := project.ReadBinding(filepath.Join(projectRoot, ".teamup", "project.json"))
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(projectRoot, binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	acquisition, err := localruntime.AcquireLifecycleLock(context.Background(), paths.AcquisitionLock)
	if err != nil {
		t.Fatal(err)
	}
	abandoned := filepath.Join(projectRoot, ".teamup", ".download-Abc123")
	if err := os.WriteFile(abandoned, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	type commandResult struct {
		output string
		err    error
	}
	waitingInstall := make(chan commandResult, 1)
	go func() {
		output, err := run(projectRoot, manager, "install", filepath.Join(root, "missing-source"))
		waitingInstall <- commandResult{output, err}
	}()
	select {
	case result := <-waitingInstall:
		t.Fatalf("install skipped active acquisition lock: %v\n%s", result.err, result.output)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := os.Lstat(abandoned); err != nil {
		t.Fatalf("active stage changed before lock release: %v", err)
	}
	if err := acquisition.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-waitingInstall:
		if result.err == nil || !strings.Contains(result.output, "abandoned package acquisition stage") {
			t.Fatalf("install did not reclaim crashed stage: %v\n%s", result.err, result.output)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("install did not finish after acquisition release")
	}
	if _, err := os.Lstat(abandoned); !os.IsNotExist(err) {
		t.Fatalf("abandoned stage remains: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(projectRoot, ".teamup", "toolchain.json")); !os.IsNotExist(err) {
		t.Fatalf("init unexpectedly selected a core: %v", err)
	}
	if output, err := run(projectRoot, manager, "version", "--json"); err != nil || !strings.Contains(output, `"schema_version":1`) || !strings.Contains(output, `"core_status":"not_installed"`) {
		t.Fatalf("init-only version: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err == nil || !strings.Contains(output, "selected core is unavailable") {
		t.Fatalf("unpinned project was not rejected: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "install", bootstrap, "--sha256", strings.Repeat("0", 64)); err == nil || !strings.Contains(output, "SHA-256") {
		t.Fatalf("mismatched digest accepted: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "install", bootstrap); err != nil {
		t.Fatalf("project install: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "help", "plugin", "enable"); err != nil || !strings.Contains(output, "teamup plugin enable") || strings.Contains(output, "--startup") || strings.Contains(output, "--config") {
		t.Fatalf("plugin enable help: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "help", "plugin", "configure"); err != nil || !strings.Contains(output, "teamup plugin configure") || !strings.Contains(output, "first-party") {
		t.Fatalf("plugin configure help: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "help", "plugin", "disable"); err != nil || !strings.Contains(output, "--yes") || !strings.Contains(output, "Session-manager") {
		t.Fatalf("plugin disable help: %v\n%s", err, output)
	}
	pinned := filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core")
	if _, err := os.Stat(pinned); err != nil {
		t.Fatalf("selected core: %v", err)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, `"plugins":[]`) {
		t.Fatalf("manager did not dispatch plugin list: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "connector", "claude", "install", "--dry-run"); err != nil || !strings.Contains(output, "Dry run only") {
		t.Fatalf("manager did not dispatch connector command: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "connector", "claude", "install"); err != nil || !strings.Contains(output, "Claude connection installed") {
		t.Fatalf("manager did not install Claude connector: %v\n%s", err, output)
	}
	mcpConfig, err := os.ReadFile(filepath.Join(projectRoot, ".mcp.json"))
	if err != nil || !bytes.Contains(mcpConfig, []byte(`"command": "`+manager+`"`)) ||
		!bytes.Contains(mcpConfig, []byte(`"TEAMUP_EXPECTED_ROOM_ID": "`+binding.ProjectID+`"`)) ||
		bytes.Contains(mcpConfig, []byte(filepath.Join(projectRoot, ".teamup", "programs", "core", "teamup-core"))) {
		t.Fatalf("Claude connector did not pin the external manager and room: %s, %v", mcpConfig, err)
	}
	bundle := filepath.Join(root, "plugin-bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"manifest.json":           `{"manifest_version":2,"plugin_id":"fixture.client","component_kind":"client","display_name":"Fixture Client","plugin_version":"1.0.0","protocol":{"min":2,"max":2},"entrypoint":{"executable":"fixture-client","arguments":[]},"managed_adapters":[],"operations":[]}`,
		"fixture-client":          "#!/bin/sh\nexit 0\n",
		"THIRD_PARTY_NOTICES.txt": "none\n",
	}
	for name, contents := range files {
		mode := os.FileMode(0o600)
		if name == "fixture-client" {
			mode = 0o700
		}
		if err := os.WriteFile(filepath.Join(bundle, name), []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("local ZIP checksum", func(t *testing.T) {
		var archive bytes.Buffer
		packed := zip.NewWriter(&archive)
		for name, contents := range files {
			header := &zip.FileHeader{Name: "plugin-bundle/" + name, Method: zip.Deflate}
			header.SetMode(0o600)
			if name == "fixture-client" {
				header.SetMode(0o700)
			}
			entry, err := packed.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write([]byte(contents)); err != nil {
				t.Fatal(err)
			}
		}
		if err := packed.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projectRoot, "plugin.zip"), archive.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if output, err := run(projectRoot, manager, "install", "./plugin.zip", "--sha256", strings.Repeat("0", 64)); err == nil || !strings.Contains(output, "package archive SHA-256 does not match expected digest") {
			t.Errorf("wrong ZIP digest: %v\n%s", err, output)
		}
		if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, `"plugins":[]`) {
			t.Errorf("wrong ZIP digest changed plugin selection: %v\n%s", err, output)
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))
		if output, err := run(projectRoot, manager, "install", "./plugin.zip", "--sha256", digest); err != nil || !strings.Contains(output, "enablement and running services are unchanged") {
			t.Fatalf("local ZIP plugin install: %v\n%s", err, output)
		}
		if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, `"fixture.client"`) {
			t.Fatalf("local ZIP plugin selection: %v\n%s", err, output)
		}
	})
	if output, err := run(projectRoot, manager, "install", bundle); err != nil || !strings.Contains(output, "enablement and running services are unchanged") {
		t.Fatalf("manager plugin install: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, "fixture.client") {
		t.Fatalf("manager plugin selection: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "plugin", "configure", "fixture.client"); err != nil || !strings.Contains(output, "No guided setup") || !strings.Contains(output, ".teamup/plugin-config/fixture.client/active") {
		t.Fatalf("manager did not delegate project-local configure: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "help", "agent", "create"); err != nil || !strings.Contains(output, "--template") || !strings.Contains(output, "--model") {
		t.Fatalf("manager did not dispatch worker help: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "agent", "create"); err == nil || !strings.Contains(output, "--template is required") {
		t.Fatalf("manager did not dispatch non-interactive worker usage: %v\n%s", err, output)
	}
	coreBytes, err := os.ReadFile(bootstrap)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	packed := tar.NewWriter(compressed)
	if err := packed.WriteHeader(&tar.Header{Name: "teamup-core", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(coreBytes))}); err != nil {
		t.Fatal(err)
	}
	if _, err := packed.Write(coreBytes); err != nil {
		t.Fatal(err)
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write(archive.Bytes())
	}))
	defer server.Close()
	certFile := filepath.Join(root, "release-fixture-cert.pem")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(certFile, certificate, 0o600); err != nil {
		t.Fatal(err)
	}
	extraEnv = append(extraEnv, "SSL_CERT_FILE="+certFile)
	url := server.URL + "/teamup-core.tar.gz"
	if output, err := run(projectRoot, manager, "install", url, "--sha256", strings.Repeat("0", 64)); err == nil || !strings.Contains(output, "mismatch") {
		t.Fatalf("wrong URL checksum accepted: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "install", url); err != nil || !strings.Contains(output, "Trusting explicit HTTPS") {
		t.Fatalf("URL installation without CLI checksum: %v\n%s", err, output)
	}
	hiddenBootstrap := bootstrap + ".hidden"
	if err := os.Rename(bootstrap, hiddenBootstrap); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, `"fixture.client"`) {
		t.Fatalf("selected project unexpectedly depends on bootstrap core: %v\n%s", err, output)
	}
	if err := os.Rename(hiddenBootstrap, bootstrap); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "plugin", "not-a-command"); err == nil || !strings.Contains(output, "unknown plugin command") {
		t.Fatalf("manager did not preserve core usage error: %v\n%s", err, output)
	}
	tampered := filepath.Join(filepath.Dir(pinned), "tampered")
	if err := os.WriteFile(tampered, []byte("tampered"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tampered, pinned); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err == nil || !strings.Contains(output, "selected core is unavailable or invalid") {
		t.Fatalf("manager fell back after pin drift: %v\n%s", err, output)
	}
	if err := os.Remove(pinned); err != nil {
		t.Fatal(err)
	}
	if output, err := run(projectRoot, manager, "version", "--json"); err != nil || !strings.Contains(output, `"core_status":"invalid"`) {
		t.Fatalf("manager did not report missing selected core: %v\n%s", err, output)
	}
}

func TestManagerDestroysInitOnlyProjectWithoutCore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping manager build")
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	manager := filepath.Join(t.TempDir(), "teamup")
	build := exec.Command("go", "build", "-o", manager, "./cmd/teamup")
	build.Dir = repo
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build manager: %v\n%s", err, output)
	}
	run := func(args ...string) (string, error) {
		command := exec.Command(manager, args...)
		command.Dir = root
		output, err := command.CombinedOutput()
		return string(output), err
	}
	if output, err := run("init"); err != nil {
		t.Fatalf("init-only project: %v\n%s", err, output)
	}
	if output, err := run("install", filepath.Join(root, "missing-source")); err == nil {
		t.Fatalf("missing install source accepted: %s", output)
	}
	crashedStage := filepath.Join(root, ".teamup", ".package-Abc123")
	if err := os.Mkdir(crashedStage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crashedStage, "teamup-core"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	nativeChat := filepath.Join(root, ".native-harness-chat")
	if err := os.WriteFile(nativeChat, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := run("delete", "--dry-run"); err != nil || !strings.Contains(output, "Remove Teamup state") || !strings.Contains(output, ".package-Abc123") {
		t.Fatalf("init-only preview: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(root, ".teamup", "project.json")); err != nil {
		t.Fatalf("dry run changed project: %v", err)
	}
	if output, err := run("delete", "--yes"); err != nil || !strings.Contains(output, "destroyed") {
		t.Fatalf("init-only destroy: %v\n%s", err, output)
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup")); !os.IsNotExist(err) {
		t.Fatalf("init-only state remains: %v", err)
	}
	if contents, err := os.ReadFile(nativeChat); err != nil || string(contents) != "preserve" {
		t.Fatalf("native chat changed: %q, %v", contents, err)
	}
}
