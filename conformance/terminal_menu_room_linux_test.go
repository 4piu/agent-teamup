//go:build linux && acceptance

package conformance

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func testMenuUpdate(t *testing.T, h *conformanceHarness) {
	const installed, newest = "0.1.0", "0.1.1"
	local := *h
	source, certificate := serveMenuCoreReleases(t, installed, newest)
	local.env = replaceEnvironment(h.env, "SSL_CERT_FILE="+certificate, "TEAMUP_RELEASE_API_BASE="+source)
	project := local.project(t, "menu-update")
	run := webProjectCommand(&local, project, 30*time.Second)
	menuCommand(t, run, "install", "core@"+installed)
	menuCommand(t, run, "start")
	before := decodeObject(t, menuCommand(t, run, "status", "--json"))
	updates, err := json.Marshal(before["updates"])
	if err != nil || !strings.Contains(string(updates), newest) {
		t.Fatalf("release fixture did not advertise core %s: %#v (%v)", newest, before, err)
	}
	pid := menuRoomPID(before)
	if before["state"] != "running" || pid <= 0 {
		t.Fatalf("expected initial room to be running: %#v", before)
	}

	menu := newMenuTerminal(t, local.root, 120, 36)
	menu.open(project, local.env, local.manager)
	menu.wait("[Room]")
	for _, tab := range []string{"[Agents]", "[Settings]", "[Plugins]", "[Help]"} {
		menu.keys("Right")
		menu.wait(tab)
	}
	menu.selectRow("Update Teamup", newest)
	menu.keys("Enter")
	menu.wait("Update Teamup now? The room stops while it updates, then starts again.", "[No]", "[Yes]")
	menu.keys("Right", "Enter")
	menu.wait("Teamup updated. Quit and reopen the menu to use the new version.")

	doc, err := toolchain.Read(project)
	if err != nil || doc.Core.Version != newest {
		t.Fatalf("core pin after menu update = %q, want %q (%v)", doc.Core.Version, newest, err)
	}
	after := decodeObject(t, menuCommand(t, run, "status", "--json"))
	newPID := menuRoomPID(after)
	if after["state"] != "running" || after["reachable"] != true || newPID <= 0 || newPID == pid {
		t.Fatalf("expected a restarted and reachable room after updating: before=%#v after=%#v", before, after)
	}
	menu.quit()
}

func menuRoomPID(status map[string]any) int64 {
	raw, _ := status["pid"].(json.Number)
	pid, _ := raw.Int64()
	return pid
}

func testMenuLeavesRoomIdle(t *testing.T, h *conformanceHarness) {
	local := *h
	// Leave time for at least one five-second menu refresh before the
	// room reaches its shortened idle timeout.
	local.env = replaceEnvironment(h.env, "TEAMUP_TEST_IDLE_TIMEOUT=8s")
	project := local.project(t, "menu-idle")
	run := webProjectCommand(&local, project, 15*time.Second)
	menuCommand(t, run, "config", "set", "on_demand", "true")
	before := decodeObject(t, menuCommand(t, run, "server", "ensure", "--json"))
	if before["state"] != "running" || before["manual_hold"] != false || before["on_demand"] != true {
		t.Fatalf("expected an unheld on-demand room before opening the menu: %#v", before)
	}

	menu := newMenuTerminal(t, local.root, 120, 36)
	menu.open(project, local.env, local.manager)
	waitForMenuRoomState(menu, "● Running", 12*time.Second)
	// Leave the terminal untouched and read the passive status externally
	// only after the menu itself has shown the room stopping on idle.
	waitForMenuRoomState(menu, "○ Stopped", 25*time.Second)
	status := decodeObject(t, menuCommand(t, run, "status", "--json"))
	if status["state"] != "not_running" || status["on_demand"] != true {
		t.Fatalf("wanted a stopped on-demand room with the menu still open: %#v", status)
	}
	// The next scheduled refresh must also leave the room stopped.
	time.Sleep(6 * time.Second)
	waitForMenuRoomState(menu, "○ Stopped", 12*time.Second)
	status = decodeObject(t, menuCommand(t, run, "status", "--json"))
	if status["state"] != "not_running" {
		t.Fatalf("menu refresh restarted the idle room: %#v", status)
	}
	menu.quit()
}

func waitForMenuRoomState(menu *menuTerminal, state string, timeout time.Duration) {
	menu.t.Helper()
	menu.waitForScreen(timeout, "the Room tab with frame status "+state, func(screen string) bool {
		header, _, _ := strings.Cut(screen, "\n")
		return strings.Contains(header, state) && strings.Contains(screen, "[Room]")
	})
}

func serveMenuCoreReleases(t *testing.T, versions ...string) (source, certificate string) {
	t.Helper()
	dir := t.TempDir()
	type releaseAsset struct {
		name string
		data []byte
	}
	releases := make(map[string]releaseAsset, len(versions))
	for _, version := range versions {
		path := filepath.Join(dir, version)
		const module = "github.com/4piu/agent-teamup/internal/buildinfo"
		flags := fmt.Sprintf("-X %[1]s.Version=%[2]s -X %[1]s.Commit=%[3]s -X %[1]s.BuildTime=2026-12-01T00:00:00Z", module, version, strings.Repeat("a", 40))
		buildBinary(t, "..", path, "-ldflags", flags, "./cmd/teamup-core")
		releases[version] = releaseAsset{
			name: "teamup-core_" + version + "_" + packageacquire.Platform() + ".tar.gz",
			data: menuCoreArchive(t, path),
		}
	}

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "https://" + r.Host
		describe := func(version string) map[string]any {
			return map[string]any{
				"tag_name": "v" + version,
				"assets": []map[string]string{
					{"name": releases[version].name, "browser_download_url": base + "/archive/" + version},
					{"name": "SHA256SUMS", "browser_download_url": base + "/checksum/" + version},
				},
			}
		}
		if r.URL.Path == "/releases" {
			list := make([]map[string]any, 0, len(versions))
			for _, version := range versions {
				list = append(list, describe(version))
			}
			_ = json.NewEncoder(w).Encode(list)
			return
		}
		route, version, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		version = strings.TrimPrefix(version, "tags/v")
		asset, found := releases[version]
		if !found {
			http.NotFound(w, r)
			return
		}
		switch route {
		case "releases":
			_ = json.NewEncoder(w).Encode(describe(version))
		case "archive":
			_, _ = w.Write(asset.data)
		case "checksum":
			_, _ = fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(asset.data), asset.name)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	certificate = filepath.Join(dir, "release-ca.pem")
	if err := os.WriteFile(certificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return server.URL + "/releases", certificate
}

func menuCoreArchive(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	archive := tar.NewWriter(gz)
	if err := archive.WriteHeader(&tar.Header{Name: "teamup-core", Mode: 0o755, Size: int64(len(data))}); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}
