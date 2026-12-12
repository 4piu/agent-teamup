package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const updateTestLauncher = `package main
import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
)
var releaseVersion string

func main() {
	if len(os.Args) == 3 && os.Args[1] == "version" && os.Args[2] == "--json" {
		manager := map[string]any{"name": "teamup", "version": releaseVersion}
		if os.Getenv("TEAMUP_TEST_UPDATE_LEGACY") != "1" {
			manager["update_handover"] = true
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"manager": manager})
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	if _, err := os.Stat(".teamup/run/update-check.json"); err != nil {
		panic(err)
	}
	executable, err := os.Executable()
	if err != nil {
		panic(err)
	}
	raw, err := json.Marshal(append([]string{cwd, executable}, os.Args[1:]...))
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(os.Getenv("TEAMUP_TEST_UPDATE_REPORT"), raw, 0600); err != nil {
		panic(err)
	}
	fmt.Println("core: 1.0.0 → 1.2.3")
	fmt.Println("teamup.session-manager: 1.0.0 → 1.2.3")
	fmt.Println("teamup.webui: 1.0.0 → 1.2.3")
	fmt.Fprintln(os.Stderr, "remaining update diagnostic")
	code, err := strconv.Atoi(os.Getenv("TEAMUP_TEST_UPDATE_EXIT"))
	if err != nil {
		panic(err)
	}
	os.Exit(code)
}
`

func TestUpdateContinuesInPublishedLauncher(t *testing.T) {
	stub := buildUpdateStub(t, handoffFixtureVersion)
	for _, wantCode := range []int{0, 1} {
		t.Run(fmt.Sprintf("exit %d", wantCode), func(t *testing.T) {
			selected, target := prepareUpdateHandoff(t, stub)
			report := filepath.Join(t.TempDir(), "invocation.json")
			t.Setenv("TEAMUP_TEST_UPDATE_REPORT", report)
			t.Setenv("TEAMUP_TEST_UPDATE_EXIT", fmt.Sprint(wantCode))

			subdir := filepath.Join(selected.Root, "subdir")
			if err := os.Mkdir(subdir, 0700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(subdir)
			stdout, stderr := captureUpdateOutput(t)
			code := runCommand([]string{"update", "--channel", "dev"})
			raw, err := os.ReadFile(report)
			if err != nil {
				t.Fatalf("published launcher never ran the remaining update: %v\nstdout: %s\nstderr: %s", err, readUpdateOutput(t, stdout), readUpdateOutput(t, stderr))
			}
			var invocation []string
			if err := json.Unmarshal(raw, &invocation); err != nil {
				t.Fatal(err)
			}
			if got, want := strings.Join(invocation, "|"), selected.Root+"|"+target+"|update|--continue-update|--channel|dev"; got != want {
				t.Fatalf("invocation = %q, want %q", got, want)
			}
			const wantOut = "teamup: none → 1.2.3-dev.202612120600\ncore: 1.0.0 → 1.2.3\nteamup.session-manager: 1.0.0 → 1.2.3\nteamup.webui: 1.0.0 → 1.2.3\n"
			if got := readUpdateOutput(t, stdout); got != wantOut {
				t.Fatalf("stdout = %q, want %q", got, wantOut)
			}
			if got, want := readUpdateOutput(t, stderr), "remaining update diagnostic\n"; got != want {
				t.Fatalf("stderr = %q, want %q", got, want)
			}
			if code != wantCode {
				t.Fatalf("exit = %d, want %d", code, wantCode)
			}
			doc, err := toolchain.Read(selected.Root)
			if err != nil || doc.Channel != "dev" {
				t.Fatalf("project channel = %q, read error = %v", doc.Channel, err)
			}
			if _, err := os.Stat(updateCheckPath(selected.Root)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("update-check cache after update: %v", err)
			}
			requirePublishedUpdateStub(t, target, stub)
		})
	}
}

func TestUpdateReportsRemainingPartsWhenPublishedLauncherCannotStart(t *testing.T) {
	stub := buildUpdateStub(t, handoffFixtureVersion)
	selected, target := prepareUpdateHandoff(t, stub)
	unavailable := filepath.Join(t.TempDir(), filepath.Base(target))
	var stdout, stderr bytes.Buffer
	output := updateOutputFunc(func(p []byte) (int, error) {
		// The launcher has passed its version check and been published by
		// the time the launcher line is written. Make its path unavailable
		// before the parent starts the continuation.
		requirePublishedUpdateStub(t, target, stub)
		if err := os.Rename(target, unavailable); err != nil {
			t.Fatal(err)
		}
		return stdout.Write(p)
	})
	err := updateProject(selected, "dev", output, &stderr, false)
	if err == nil || errors.Is(err, errUpdateAlreadyReported) {
		t.Fatalf("start failure returned %v", err)
	}
	if got, want := stdout.String(), "teamup: none → 1.2.3-dev.202612120600\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	parts := []string{"core", "teamup.session-manager", "teamup.webui"}
	if len(lines) != len(parts) {
		t.Fatalf("stderr = %q, want one diagnostic per remaining part", stderr.String())
	}
	for i, part := range parts {
		prefix := part + ": the updated teamup command couldn't be started: "
		if !strings.HasPrefix(lines[i], prefix) || len(lines[i]) == len(prefix) {
			t.Fatalf("diagnostic = %q, want %q followed by a reason", lines[i], prefix)
		}
	}
	// A launch error leaves the published bytes intact and does not roll
	// back the installation, even though the test moved the file aside.
	requirePublishedUpdateStub(t, unavailable, stub)
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("launcher unexpectedly restored: %v", err)
	}
}

type updateOutputFunc func([]byte) (int, error)

func (f updateOutputFunc) Write(p []byte) (int, error) { return f(p) }

const handoffFixtureVersion = "1.2.3-dev.202612120600"

func buildUpdateStub(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	source, stub := filepath.Join(dir, "main.go"), filepath.Join(dir, toolchain.ProgramName("stub"))
	if err := os.WriteFile(source, []byte(updateTestLauncher), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-ldflags", "-X main.releaseVersion="+version, "-o", stub, source)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build update stub: %v\n%s", err, out)
	}
	return stub
}

func prepareUpdateHandoff(t *testing.T, stub string) (project.Project, string) {
	t.Helper()
	home := t.TempDir()
	localAppData := setInstallFixtureHome(t, home)
	if err := os.MkdirAll(localAppData, 0700); err != nil {
		t.Fatal(err)
	}
	target, err := launcherPath()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(target)+string(os.PathListSeparator)+os.Getenv("PATH"))
	selected, err := project.Init(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pinUpdateParts(t, selected, "teamup.webui", "teamup.session-manager")
	name := "teamup_" + handoffFixtureVersion + "_" + packageacquire.Platform() + ".tar.gz"
	archive := tarGz(t, stub, toolchain.ProgramName("teamup"))
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases":
			_ = json.NewEncoder(w).Encode([]any{map[string]any{
				"tag_name": "dev", "prerelease": true,
				"assets": []map[string]string{
					{"name": name, "browser_download_url": server.URL + "/asset"},
					{"name": "SHA256SUMS", "browser_download_url": server.URL + "/sums"},
				},
			}})
		case "/asset":
			_, _ = w.Write(archive)
		case "/sums":
			_, _ = fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(archive), name)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	trustServer(t, server)
	t.Setenv("TEAMUP_RELEASE_API_BASE", server.URL+"/releases")
	t.Chdir(selected.Root)
	writeUpdateCache(selected.Root, updateCheckFile{CheckedAt: time.Now(), Channel: "stable", Newest: map[string]string{"core": "9.9.9"}})
	if _, err := os.Stat(updateCheckPath(selected.Root)); err != nil {
		t.Fatal(err)
	}
	return selected, target
}

func pinUpdateParts(t *testing.T, selected project.Project, plugins ...string) {
	t.Helper()
	digest := strings.Repeat("a", 64)
	doc := toolchain.Document{
		FormatVersion:   toolchain.FormatVersion,
		Platform:        toolchain.Platform,
		Core:            toolchain.Core{Source: "file", SourceRef: selected.Root, Version: "1.0.0", Commit: strings.Repeat("a", 40), BuildTime: "2026-12-12T06:00:00Z", ExecutableSHA256: digest},
		Plugins:         map[string]toolchain.Plugin{},
		PluginRevisions: map[string]int64{},
	}
	for _, id := range plugins {
		doc.Plugins[id] = toolchain.Plugin{Source: "file", SourceRef: selected.Root, Version: "1.0.0", Revision: 1, Manifest: ".teamup/programs/plugins/" + id + "/bundle/manifest.json", ManifestSHA256: digest, ExecutableSHA256: digest, BundleSHA256: digest}
		doc.PluginRevisions[id] = 1
	}
	if err := toolchain.Create(selected.Root, doc); err != nil {
		t.Fatal(err)
	}
}

func captureUpdateOutput(t *testing.T) (stdout, stderr *os.File) {
	t.Helper()
	open := func() *os.File {
		file, err := os.CreateTemp(t.TempDir(), "output")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	stdout, stderr = open(), open()
	oldStdout, oldStderr := os.Stdout, os.Stderr
	t.Cleanup(func() { os.Stdout, os.Stderr = oldStdout, oldStderr })
	os.Stdout, os.Stderr = stdout, stderr
	return stdout, stderr
}

func readUpdateOutput(t *testing.T, file *os.File) string {
	t.Helper()
	raw, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func requirePublishedUpdateStub(t *testing.T, target, stub string) {
	t.Helper()
	want, err := os.ReadFile(stub)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("installed launcher differs from release: %v", err)
	}
}
