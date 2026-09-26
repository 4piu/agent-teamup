package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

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
	for path, pkg := range map[string]string{manager: "./cmd/teamup-manager", bootstrap: "./cmd/teamup"} {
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
	if output, err := run(projectRoot, manager, "help", "enable"); err != nil || !strings.Contains(output, "teamup enable") || strings.Contains(output, "--startup") || strings.Contains(output, "--config") {
		t.Fatalf("standalone enable help: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "help", "configure"); err != nil || !strings.Contains(output, "teamup configure") || !strings.Contains(output, "first-party") {
		t.Fatalf("standalone configure help: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "help", "disable"); err != nil || !strings.Contains(output, "--yes") || !strings.Contains(output, "session manager") {
		t.Fatalf("standalone disable help: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "install"); err == nil || !strings.Contains(output, "usage: teamup install") {
		t.Fatalf("missing install source: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "init", "."); err != nil {
		t.Fatalf("manager init: %v\n%s", err, output)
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
	pinned := filepath.Join(projectRoot, ".teamup", "bin", "teamup-core")
	if _, err := os.Stat(pinned); err != nil {
		t.Fatalf("selected core: %v", err)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, `"plugins":[]`) {
		t.Fatalf("manager did not dispatch plugin list: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "connector", "claude", "install", "--dry-run"); err != nil || !strings.Contains(output, "Dry run only") {
		t.Fatalf("manager did not dispatch connector command: %v\n%s", err, output)
	}
	bundle := filepath.Join(root, "plugin-bundle")
	if err := os.Mkdir(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"manifest.json":           `{"manifest_version":2,"plugin_id":"fixture.client","component_kind":"client","display_name":"Fixture Client","plugin_version":"1.0.0","protocol":{"min":2,"max":2},"entrypoint":{"executable":"fixture-client","arguments":[]},"startup_modes":["manual"],"requested_permissions":[],"managed_adapters":[],"operations":[]}`,
		"fixture-client":          "#!/bin/sh\nexit 0\n",
		"LICENSE":                 "fixture license\n",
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
	if output, err := run(projectRoot, manager, "install", bundle); err != nil || !strings.Contains(output, "not enabled") {
		t.Fatalf("manager plugin install: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "plugin", "list", "--json"); err != nil || !strings.Contains(output, "fixture.client") {
		t.Fatalf("manager plugin selection: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "configure", "fixture.client"); err != nil || !strings.Contains(output, "No guided setup") || !strings.Contains(output, ".teamup/plugin-config/fixture.client/active") {
		t.Fatalf("manager did not delegate project-local configure: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "help", "worker", "spawn"); err != nil || !strings.Contains(output, "--harness") || !strings.Contains(output, "--model") {
		t.Fatalf("manager did not dispatch worker help: %v\n%s", err, output)
	}
	if output, err := run(projectRoot, manager, "worker", "spawn"); err == nil || !strings.Contains(output, "--harness is required") {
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
	if output, err := run(projectRoot, manager, "not-a-command"); err == nil || !strings.Contains(output, "unknown command") {
		t.Fatalf("manager did not preserve core usage error: %v\n%s", err, output)
	}
	tampered := filepath.Join(projectRoot, ".teamup", "bin", "tampered")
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
	build := exec.Command("go", "build", "-o", manager, "./cmd/teamup-manager")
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
	if output, err := run("destroy", "--dry-run"); err != nil || !strings.Contains(output, "Remove init-only") {
		t.Fatalf("init-only preview: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(root, ".teamup", "project.json")); err != nil {
		t.Fatalf("dry run changed project: %v", err)
	}
	if output, err := run("destroy", "--yes"); err != nil || !strings.Contains(output, "destroyed") {
		t.Fatalf("init-only destroy: %v\n%s", err, output)
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup")); !os.IsNotExist(err) {
		t.Fatalf("init-only state remains: %v", err)
	}
}
