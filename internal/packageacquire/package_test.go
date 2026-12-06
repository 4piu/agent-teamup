package packageacquire

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/toolchain"
	"github.com/4piu/agent-teamup/testenv"
)

func archiveFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	var data bytes.Buffer
	compressed := gzip.NewWriter(&data)
	writer := tar.NewWriter(compressed)
	for name, contents := range files {
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(contents)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(contents)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "bundle.tar.gz")
	if err := os.WriteFile(name, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestUnpackCorePluginAndRejectTraversal(t *testing.T) {
	state := privateStageFixture(t)
	core := archiveFixture(t, map[string]string{toolchain.ProgramName("teamup-core"): "#!/bin/sh\n"})
	kind, artifact, digest, cleanup, err := Unpack(core, state)
	defer cleanup()
	if err != nil || kind != "core" || len(digest) != 64 {
		t.Fatalf("core unpack: %q %q %q %v", kind, artifact, digest, err)
	}
	testenv.AssertPrivateFixture(t, artifact, 0o700)
	plugin := archiveFixture(t, map[string]string{"plugin_1.0/manifest.json": "{}", "plugin_1.0/executable": "bin"})
	kind, artifact, _, cleanupPlugin, err := Unpack(plugin, state)
	defer cleanupPlugin()
	if err != nil || kind != "plugin" || filepath.Base(artifact) != "plugin_1.0" {
		t.Fatalf("plugin unpack: %q %q %v", kind, artifact, err)
	}
	bad := archiveFixture(t, map[string]string{"../outside": "bad"})
	_, _, _, cleanupBad, err := Unpack(bad, state)
	defer cleanupBad()
	if err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Fatalf("accepted traversal: %v", err)
	}
}

func TestDownloadPinsWithoutUserChecksumAndRejectsMismatch(t *testing.T) {
	archive := archiveFixture(t, map[string]string{"teamup-core": "data"})
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write(data)
	}))
	defer server.Close()
	state := t.TempDir()
	path, digest, cleanup, err := Download(context.Background(), server.Client(), server.URL+"/bundle.tar.gz", state, "")
	defer cleanup()
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(data)
	if digest != hex.EncodeToString(want[:]) {
		t.Fatalf("download digest %s, want %x", digest, want)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	_, _, failedCleanup, err := Download(context.Background(), server.Client(), server.URL+"/bundle.tar.gz", state, strings.Repeat("0", 64))
	defer failedCleanup()
	if err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("accepted wrong digest: %v", err)
	}
	if _, _, cleanupQuery, err := Download(context.Background(), server.Client(), server.URL+"/bundle?token=secret", state, ""); err == nil {
		cleanupQuery()
		t.Fatal("accepted query-bearing URL")
	}
}

func TestUncheckedURLCannotRedirectToAnotherHost(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte("payload"))
	}))
	defer target.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.Redirect(writer, request, target.URL+"/bundle.tar.gz", http.StatusFound)
	}))
	defer source.Close()
	_, _, cleanup, err := Download(context.Background(), source.Client(), source.URL+"/bundle.tar.gz", t.TempDir(), "")
	defer cleanup()
	if err == nil || !strings.Contains(err.Error(), "another host") {
		t.Fatalf("unchecked cross-host redirect was accepted: %v", err)
	}
}

func TestResolveLatestReleaseByVersionAndChecksum(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/releases":
			_, _ = fmt.Fprintf(writer, `[
{"tag_name":"v1.9.0","assets":[{"name":"teamup-core_1.9.0_%s.tar.gz","browser_download_url":%q},{"name":"SHA256SUMS","browser_download_url":%q}]},
{"tag_name":"v1.10.0","assets":[{"name":"teamup-core_1.10.0_%s.tar.gz","browser_download_url":%q},{"name":"SHA256SUMS","browser_download_url":%q}]},
{"tag_name":"v2.0.0-rc.1","prerelease":true,"assets":[]}]`, Platform(), server.URL+"/old", server.URL+"/sums", Platform(), server.URL+"/new", server.URL+"/sums")
		case "/sums":
			_, _ = fmt.Fprintf(writer, "%s  teamup-core_1.10.0_%s.tar.gz\n", strings.Repeat("a", 64), Platform())
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	selected, err := ResolveRelease(context.Background(), server.Client(), server.URL+"/releases", ChannelStable, "core", "latest")
	if err != nil || selected.Version != "1.10.0" || selected.ArchiveURL != server.URL+"/new" {
		t.Fatalf("latest release: %#v %v", selected, err)
	}
	digest, err := ReleaseChecksum(context.Background(), server.Client(), selected.ChecksumURL, selected.ArchiveName)
	if err != nil || digest != strings.Repeat("a", 64) {
		t.Fatalf("checksum: %q %v", digest, err)
	}
}
