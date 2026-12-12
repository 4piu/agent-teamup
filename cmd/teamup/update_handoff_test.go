package main

import (
	"bytes"
	"context"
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

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

const updateTestLauncher = `package main
import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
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
	handle, err := strconv.ParseUint(os.Getenv("TEAMUP_UPDATE_HANDOVER_FD"), 10, 64)
	if err != nil {
		panic(err)
	}
	grant := bufio.NewReader(os.NewFile(uintptr(handle), "handover"))
	channel, err := grant.ReadString('\n')
	if err != nil || channel != "dev\n" {
		panic(fmt.Sprintf("unexpected handover grant %q (%v)", channel, err))
	}
	handle, err = strconv.ParseUint(os.Getenv("TEAMUP_UPDATE_HANDOVER_REQUEST_FD"), 10, 64)
	if err != nil {
		panic(err)
	}
	request := os.NewFile(uintptr(handle), "handover-request")
	cwd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	if _, err := os.Stat(".teamup/run/update-check.json"); err != nil {
		panic(err)
	}
	if marker := os.Getenv("TEAMUP_TEST_UPDATE_PAUSE"); marker != "" {
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			panic(err)
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			panic(err)
		}
	}
	if _, err := request.Write([]byte{1}); err != nil {
		panic(err)
	}
	if reply, err := grant.ReadByte(); err != nil || reply != 1 {
		panic(fmt.Sprintf("unexpected handover reply %d (%v)", reply, err))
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
	if os.Getenv("TEAMUP_TEST_UPDATE_REPORT_VERSION") == "1" {
		fmt.Println("running version " + releaseVersion)
	}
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
			if len(invocation) != 6 || invocation[0] != selected.Root || strings.Join(invocation[2:], "|") != "update|--continue-update|--channel|dev" {
				t.Fatalf("unexpected invocation: %q", invocation)
			}
			copyPath := invocation[1]
			if filepath.Base(copyPath) != filepath.Base(target) || filepath.Dir(filepath.Dir(copyPath)) != filepath.Join(selected.Root, ".teamup") || copyPath == target {
				t.Fatalf("continuation did not run from a private launcher copy: %q", copyPath)
			}
			if _, err := os.Stat(filepath.Dir(copyPath)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("private launcher directory after update: %v", err)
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

func TestUpdateReportsRemainingPartsWhenCheckedLauncherCannotStart(t *testing.T) {
	stub := buildUpdateStub(t, handoffFixtureVersion)
	selected, target := prepareUpdateHandoff(t, stub)
	var checkedCopy string
	var stdout, stderr bytes.Buffer
	output := updateOutputFunc(func(p []byte) (int, error) {
		// Remove the checked copy after publication and before child start.
		requirePublishedUpdateStub(t, target, stub)
		matches, err := filepath.Glob(filepath.Join(selected.Root, ".teamup", ".update-launcher-*", filepath.Base(target)))
		if err != nil || len(matches) != 1 {
			t.Fatalf("checked launcher copies: %q (%v)", matches, err)
		}
		checkedCopy = matches[0]
		requirePublishedUpdateStub(t, checkedCopy, stub)
		if err := os.Remove(checkedCopy); err != nil {
			t.Fatal(err)
		}
		return stdout.Write(p)
	})
	err := updateProject(selected, updateOptions{channel: "dev"}, output, &stderr)
	if code := updateExitStatus(err, &stderr); code != 1 {
		t.Fatalf("start failure exit = %d (%v), want 1", code, err)
	}
	if got, want := stdout.String(), "teamup: none → 1.2.3-dev.202612120600\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	parts := []string{"core", "teamup.session-manager", "teamup.webui"}
	if len(lines) != len(parts)+1 || lines[len(parts)] != "teamup: update did not finish" {
		t.Fatalf("stderr = %q, want one diagnostic per remaining part and the update summary", stderr.String())
	}
	for i, part := range parts {
		prefix := part + ": the updated teamup command couldn't be started: "
		if !strings.HasPrefix(lines[i], prefix) || len(lines[i]) == len(prefix) {
			t.Fatalf("diagnostic = %q, want %q followed by a reason", lines[i], prefix)
		}
	}
	requirePublishedUpdateStub(t, target, stub)
	if _, err := os.Stat(filepath.Dir(checkedCopy)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private launcher directory after start failure: %v", err)
	}
}

func TestUpdateHandoffIgnoresReplacementAtInstalledPath(t *testing.T) {
	stub := buildUpdateStub(t, handoffFixtureVersion)
	replacement := buildUpdateStub(t, "1.0.0")
	selected, target := prepareUpdateHandoff(t, stub)
	report := filepath.Join(t.TempDir(), "invocation.json")
	t.Setenv("TEAMUP_TEST_UPDATE_REPORT", report)
	t.Setenv("TEAMUP_TEST_UPDATE_EXIT", "0")
	t.Setenv("TEAMUP_TEST_UPDATE_REPORT_VERSION", "1")
	var stdout, stderr bytes.Buffer
	replaced := false
	output := updateOutputFunc(func(p []byte) (int, error) {
		if !replaced {
			replaced = true
			requirePublishedUpdateStub(t, target, stub)
			staged := filepath.Join(filepath.Dir(target), toolchain.ProgramName("racing-launcher"))
			if err := copyFile(replacement, staged, 0755); err != nil {
				t.Fatal(err)
			}
			if err := publishLauncher(staged, target); err != nil {
				t.Fatal(err)
			}
		}
		return stdout.Write(p)
	})
	if err := updateProject(selected, updateOptions{channel: "dev"}, output, &stderr); err != nil {
		t.Fatalf("update after concurrent publication: %v\n%s%s", err, &stdout, &stderr)
	}
	if got := stdout.String(); !strings.Contains(got, "running version "+handoffFixtureVersion+"\n") {
		t.Fatalf("continuation did not run the checked version: %s", got)
	}
	requirePublishedUpdateStub(t, target, replacement)
}

func TestUpdateHandoffKeepsProjectAcquisitionLocked(t *testing.T) {
	stub := buildUpdateStub(t, handoffFixtureVersion)
	otherLauncher := filepath.Join(t.TempDir(), toolchain.ProgramName("competing-launcher"))
	buildVersioned(t, "./cmd/teamup", otherLauncher, "1.0.0", "-overlay", updateReleaseTLSOverlay(t))
	selected, _ := prepareUpdateHandoff(t, stub)
	marker := filepath.Join(t.TempDir(), "continuation-paused")
	t.Setenv("TEAMUP_TEST_UPDATE_PAUSE", marker)
	t.Setenv("TEAMUP_TEST_UPDATE_REPORT", filepath.Join(t.TempDir(), "invocation.json"))
	t.Setenv("TEAMUP_TEST_UPDATE_EXIT", "0")
	paths, err := localruntime.ResolvePathsForLock(selected.Root, selected.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	stdin, resume, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	defer resume.Close()
	oldStdin := os.Stdin
	os.Stdin = stdin
	defer func() { os.Stdin = oldStdin }()
	stdout, stderr := captureUpdateOutput(t)
	done := make(chan int, 1)
	go func() {
		done <- runCommand([]string{"update", "--channel", "dev"})
	}()

	var paused bool
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
		if _, err := os.Stat(marker); err == nil {
			paused = true
			break
		}
		select {
		case code := <-done:
			t.Fatalf("update exited %d before the continuation paused\n%s%s", code, readUpdateOutput(t, stdout), readUpdateOutput(t, stderr))
		case <-time.After(10 * time.Millisecond):
		}
	}

	if !paused {
		t.Fatal("continuation never paused")
	}
	// A second real command must wait for both halves of this update.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	competitor := exec.CommandContext(ctx, otherLauncher, "update", "--channel", "stable")
	competitor.Dir = selected.Root
	var competitorOutput bytes.Buffer
	competitor.Stdout, competitor.Stderr = &competitorOutput, &competitorOutput
	if err := competitor.Start(); err != nil {
		t.Fatal(err)
	}
	competingDone := make(chan error, 1)
	go func() { competingDone <- competitor.Wait() }()
	select {
	case err := <-competingDone:
		t.Fatalf("second update finished during the first handover: %v\n%s", err, &competitorOutput)
	case <-time.After(250 * time.Millisecond):
	}
	if lock, err := localruntime.TryAcquireLifecycleLock(paths.AcquisitionLock); err == nil {
		_ = lock.Release()
		t.Fatal("another command acquired the project lock during the handover")
	}
	doc, err := toolchain.Read(selected.Root)
	if err != nil || doc.Channel != "dev" || doc.Core.Version != "1.0.0" ||
		doc.Plugins["teamup.session-manager"].Version != "1.0.0" || doc.Plugins["teamup.webui"].Version != "1.0.0" {
		t.Fatalf("second update touched the project during the handover: %+v, %v", doc, err)
	}
	_ = resume.Close()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("update exited %d\n%s%s", code, readUpdateOutput(t, stdout), readUpdateOutput(t, stderr))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("update did not finish after resuming the continuation")
	}
	if err := <-competingDone; err != nil {
		t.Fatalf("second update failed after the first child exited: %v\n%s", err, &competitorOutput)
	}
	doc, err = toolchain.Read(selected.Root)
	if err != nil || doc.Channel != "stable" {
		t.Fatalf("second update did not write its channel after the handover: %q (%v)", doc.Channel, err)
	}
	lock, err := localruntime.TryAcquireLifecycleLock(paths.AcquisitionLock)
	if err != nil {
		t.Fatalf("project lock was not released after the update: %v", err)
	}
	_ = lock.Release()
}

func TestUpdateRejectsStandaloneContinuation(t *testing.T) {
	stub := buildUpdateStub(t, handoffFixtureVersion)
	selected, _ := prepareUpdateHandoff(t, stub)
	t.Setenv("TEAMUP_UPDATE_HANDOVER_FD", "")
	stdout, stderr := captureUpdateOutput(t)
	code := runCommand([]string{"update", "--continue-update", "--channel", "dev"})
	if code != 1 || readUpdateOutput(t, stdout) != "" {
		t.Fatalf("standalone continuation exit=%d\nstdout: %s\nstderr: %s", code, readUpdateOutput(t, stdout), readUpdateOutput(t, stderr))
	}
	doc, err := toolchain.Read(selected.Root)
	if err != nil || doc.Channel != "" {
		t.Fatalf("standalone continuation changed the channel to %q (%v)", doc.Channel, err)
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
	trustUpdateReleaseFixture(t, server)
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
