package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/packageacquire"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
)

func TestUpdateUsage(t *testing.T) {
	for _, args := range [][]string{{"--channel"}, {"--channel", "beta"}, {"--channel", "stable", "--channel", "dev"}, {"x"}} {
		err := runUpdate(args)
		if err == nil || !strings.Contains(err.Error(), "usage") && !strings.Contains(err.Error(), "--channel must be stable or dev") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if err := runUpdate([]string{"--channel", "beta"}); err == nil || err.Error() != "--channel must be stable or dev" {
		t.Fatalf("bad channel: %v", err)
	}
}

func TestUpdateRejectsRetiredChannel(t *testing.T) {
	t.Chdir(t.TempDir())
	const retiredChannel = "night" + "ly"
	if err := runUpdate([]string{"--channel", retiredChannel}); err == nil || err.Error() != "--channel must be stable or dev" {
		t.Fatalf("retired channel: %v", err)
	}
}

// buildVersioned builds the teamup command or the core stamped with version.
func buildVersioned(t *testing.T, pkg, out, version string, buildFlags ...string) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	module := "github.com/4piu/agent-teamup/internal/buildinfo"
	ldflags := fmt.Sprintf("-X %[1]s.Version=%[2]s -X %[1]s.Commit=%[3]s -X %[1]s.BuildTime=2026-12-04T00:00:00Z", module, version, strings.Repeat("a", 40))
	args := append([]string{"build", "-ldflags", ldflags, "-o", out}, buildFlags...)
	command := exec.Command("go", append(args, pkg)...)
	command.Dir = repo
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, output)
	}
}

func tarGz(t *testing.T, path, name string) []byte {
	t.Helper()
	return tarGzEntries(t, map[string]string{name: path})
}

// tarGzEntries maps archive names to their local fixture files.
func tarGzEntries(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for name, file := range entries {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// TestUpdateBothChannels uses a fake release source that serves v0.1.0 and
// a newer dev; update follows, records and leaves the channel.
func TestUpdateBothChannels(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping release builds")
	}
	work := t.TempDir()
	platform := packageacquire.Platform()
	const stable, devVersion = "0.1.0", "0.1.1-dev.202612060600"
	files := map[string][]byte{}
	sums := map[string]string{}
	overlay := updateReleaseTLSOverlay(t)
	for _, version := range []string{stable, devVersion} {
		for _, part := range []struct{ pkg, binary, archive string }{{"./cmd/teamup", "teamup", "teamup"}, {"./cmd/teamup-core", "teamup-core", "teamup-core"}} {
			built := filepath.Join(work, toolchain.ProgramName(part.binary+"-"+version))
			if part.archive == "teamup" {
				buildVersioned(t, part.pkg, built, version, "-overlay", overlay)
			} else {
				buildVersioned(t, part.pkg, built, version)
			}
			name := part.archive + "_" + version + "_" + platform + ".tar.gz"
			files[name] = tarGz(t, built, toolchain.ProgramName(part.binary))
			digest := sha256.Sum256(files[name])
			sums[version] += hex.EncodeToString(digest[:]) + "  " + name + "\n"
		}
	}
	legacyLauncher := buildUpdateStub(t, stable)
	for _, version := range []string{stable, devVersion} {
		webName := "teamup-webui_" + version + "_" + platform + ".tar.gz"
		files[webName] = updateWebUIArchive(t, version)
		files[webName+".sha256"] = fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(files[webName]), webName)
	}
	var server *httptest.Server
	requestStarted := make(chan struct{}, 1)
	finishRequest := make(chan struct{})
	// A newer stable release whose command asset is really the old build
	// (so it reports another version) and whose core is sound.
	const broken = "0.1.2"
	var failing, refuseDevCore, omitDevCore atomic.Bool
	built := filepath.Join(work, toolchain.ProgramName("teamup-core-"+broken))
	buildVersioned(t, "./cmd/teamup-core", built, broken)
	coreName := "teamup-core_" + broken + "_" + platform + ".tar.gz"
	managerName := "teamup_" + broken + "_" + platform + ".tar.gz"
	files[coreName] = tarGz(t, built, toolchain.ProgramName("teamup-core"))
	files[managerName] = files["teamup_"+stable+"_"+platform+".tar.gz"]
	for _, name := range []string{coreName, managerName} {
		digest := sha256.Sum256(files[name])
		sums[broken] += hex.EncodeToString(digest[:]) + "  " + name + "\n"
	}
	release := func(tag string, prerelease bool, version string) map[string]any {
		assets := []map[string]string{}
		for _, name := range []string{"teamup_" + version + "_" + platform + ".tar.gz", "teamup-core_" + version + "_" + platform + ".tar.gz"} {
			if omitDevCore.Load() && version == devVersion && strings.HasPrefix(name, "teamup-core_") {
				continue
			}
			assets = append(assets, map[string]string{"name": name, "browser_download_url": server.URL + "/assets/" + name})
		}
		if version == stable || version == devVersion {
			webName := "teamup-webui_" + version + "_" + platform + ".tar.gz"
			for _, name := range []string{webName, webName + ".sha256"} {
				assets = append(assets, map[string]string{"name": name, "browser_download_url": server.URL + "/assets/" + name})
			}
		}
		assets = append(assets, map[string]string{"name": "SHA256SUMS", "browser_download_url": server.URL + "/sums/" + version})
		return map[string]any{"tag_name": tag, "prerelease": prerelease, "assets": assets}
	}
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/lock-check/tags/dev":
			select {
			case requestStarted <- struct{}{}:
			default:
			}
			select {
			case <-finishRequest:
				_, _ = fmt.Fprint(w, "[]")
			case <-r.Context().Done():
			}
		case r.URL.Path == "/releases":
			list := []any{release("dev", true, devVersion), release("v0.1.0", false, stable)}
			if failing.Load() {
				list = append(list, release("v"+broken, false, broken))
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.URL.Path == "/releases/tags/dev":
			_ = json.NewEncoder(w).Encode(release("dev", true, devVersion))
		case r.URL.Path == "/releases/tags/v"+stable:
			_ = json.NewEncoder(w).Encode(release("v"+stable, false, stable))
		case r.URL.Path == "/releases/tags/v"+broken:
			_ = json.NewEncoder(w).Encode(release("v"+broken, false, broken))
		case r.URL.Path == "/assets/teamup-core_"+devVersion+"_"+platform+".tar.gz" && refuseDevCore.Load():
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			_, _ = w.Write(files[strings.TrimPrefix(r.URL.Path, "/assets/")])
		case strings.HasPrefix(r.URL.Path, "/sums/"):
			_, _ = fmt.Fprint(w, sums[strings.TrimPrefix(r.URL.Path, "/sums/")])
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	trustUpdateReleaseFixture(t, server)
	t.Setenv("TEAMUP_RELEASE_API_BASE", server.URL+"/releases")
	home := t.TempDir()
	localAppData := setInstallFixtureHome(t, home)
	useTestConfig(t)
	if err := os.MkdirAll(localAppData, 0o700); err != nil {
		t.Fatal(err)
	}
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	step := func(channel, wantChannel string, want ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if err := updateProject(selected, updateOptions{channel: channel}, &stdout, &stderr); err != nil {
			t.Fatalf("update %q: %v\n%s%s", channel, err, stdout.String(), stderr.String())
		}
		if got := strings.Split(strings.TrimSpace(stdout.String()), "\n"); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("update %q output:\n%s\nwant %q", channel, stdout.String(), want)
		}
		saved, err := readChannel()
		if err != nil || saved != wantChannel {
			t.Fatalf("channel %q (%v), want %q", saved, err, wantChannel)
		}
	}
	// The first update goes through the real command and the real standard
	// output: only the part lines may appear there, however much the core
	// install itself reports.
	t.Chdir(selected.Root)
	captured, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	realStdout := os.Stdout
	os.Stdout = captured
	runErr := runUpdate(nil)
	os.Stdout = realStdout
	if err := errors.Join(runErr, captured.Close()); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(captured.Name())
	if err != nil {
		t.Fatal(err)
	}
	if want := "teamup: none → " + stable + "\ncore: none → " + stable + "\n"; string(written) != want {
		t.Fatalf("standard output:\n%s\nwant:\n%s", written, want)
	}
	step("", "stable", "teamup: up to date ("+stable+")", "core: up to date ("+stable+")")
	step("dev", "dev", "teamup: "+stable+" → "+devVersion, "core: "+stable+" → "+devVersion)
	step("", "dev", "teamup: up to date ("+devVersion+")", "core: up to date ("+devVersion+")")
	step("stable", "stable", "teamup: "+devVersion+" → "+stable, "core: "+devVersion+" → "+stable)
	step("stable", "stable", "teamup: up to date ("+stable+")", "core: up to date ("+stable+")")

	checkRemainingParts := func(t *testing.T, launcherLine string) {
		t.Helper()
		selected, err := project.Init(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Chdir(selected.Root)
		oldCore := filepath.Join(work, toolchain.ProgramName("teamup-core-"+devVersion))
		oldPlugin := filepath.Join(t.TempDir(), "webui.tar.gz")
		if err := os.WriteFile(oldPlugin, updateWebUIArchive(t, devVersion), 0600); err != nil {
			t.Fatal(err)
		}
		for _, pkg := range []string{oldCore, oldPlugin} {
			if err := runInstall([]string{pkg}); err != nil {
				t.Fatalf("install older fixture: %v", err)
			}
		}
		stdout, stderr := captureUpdateOutput(t)
		if code := runCommand([]string{"update"}); code != 0 {
			t.Fatalf("update exit = %d\n%s", code, readUpdateOutput(t, stderr))
		}
		want := launcherLine + fmt.Sprintf("\ncore: %[2]s → %[1]s\nteamup.webui: %[2]s → %[1]s\n", stable, devVersion)
		if got := readUpdateOutput(t, stdout); got != want {
			t.Fatalf("stdout = %q, want %q", got, want)
		}
		doc, err := toolchain.Read(selected.Root)
		if err != nil || doc.Core.Version != stable || doc.Plugins["teamup.webui"].Version != stable {
			t.Fatalf("remaining parts were not updated: %+v, %v", doc, err)
		}
	}
	t.Run("current launcher updates core and plugins itself", func(t *testing.T) {
		checkRemainingParts(t, "teamup: up to date ("+stable+")")
	})

	// A part that fails is reported, leaves its file untouched and fails the
	// command, while the other parts still update.
	target, err := launcherPath()
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	failing.Store(true)
	var stdout, stderr bytes.Buffer
	if err := updateProject(selected, updateOptions{}, &stdout, &stderr); err == nil {
		t.Fatalf("a failed part must fail the update:\n%s%s", stdout.String(), stderr.String())
	}
	if !strings.HasPrefix(stderr.String(), "teamup: ") {
		t.Fatalf("failure not reported on stderr: %q", stderr.String())
	}
	if strings.TrimSpace(stdout.String()) != "core: "+stable+" → "+broken {
		t.Fatalf("core line missing: %q", stdout.String())
	}
	after, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("a failed update changed the teamup command (%v)", err)
	}

	t.Run("running room updates its pins independently", func(t *testing.T) {
		failing.Store(false)
		t.Setenv("PATH", filepath.Dir(target)+string(os.PathListSeparator)+os.Getenv("PATH"))
		archive := filepath.Join(t.TempDir(), "webui.tar.gz")
		if err := os.WriteFile(archive, updateWebUIArchive(t, stable), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := runInstall([]string{archive}); err != nil {
			t.Fatal(err)
		}
		paths, err := localruntime.ResolvePaths(selected.Root, selected.Binding.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		descriptor, err := localruntime.NewDescriptor(paths.ProjectRoot, paths.ProjectID, paths.SocketPath, localruntime.StateReady)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(descriptor)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.DescriptorPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		refuseDevCore.Store(true)
		defer refuseDevCore.Store(false)
		stdout, stderr := captureUpdateOutput(t)
		code := runCommand([]string{"update", "--channel", "dev"})
		if code != 1 || !strings.Contains(readUpdateOutput(t, stderr), "core: ") {
			t.Fatalf("failed core download exit = %d, stderr = %s", code, readUpdateOutput(t, stderr))
		}
		want := fmt.Sprintf("teamup: %s → %s\nteamup.webui: %s → %s\n", stable, devVersion, stable, devVersion)
		if got := readUpdateOutput(t, stdout); got != want {
			t.Fatalf("partial update stdout = %q, want %q", got, want)
		}
		doc, err := toolchain.Read(selected.Root)
		if err != nil || doc.Core.Version != broken || doc.Plugins["teamup.webui"].Version != devVersion {
			t.Fatalf("partial update pins = %+v, %v", doc, err)
		}
		refuseDevCore.Store(false)
		execUpdate := exec.CommandContext(t.Context(), target, "update")
		execUpdate.Dir = selected.Root
		output, err := execUpdate.Output()
		if err != nil {
			t.Fatalf("retry while running: %v", err)
		}
		want = fmt.Sprintf("teamup: up to date (%s)\ncore: %s → %s\nteamup.webui: up to date (%s)\n", devVersion, broken, devVersion, devVersion)
		if string(output) != want {
			t.Fatalf("successful update stdout = %q, want %q", output, want)
		}
		doc, err = toolchain.Read(selected.Root)
		if err != nil || doc.Core.Version != devVersion {
			t.Fatalf("core after retry = %+v, %v", doc.Core, err)
		}
	})

	t.Run("outside a project only updates the launcher", func(t *testing.T) {
		t.Chdir(t.TempDir())
		stdout, stderr := captureUpdateOutput(t)
		if code := runCommand([]string{"update"}); code != 0 {
			t.Fatalf("update exit = %d: %s", code, readUpdateOutput(t, stderr))
		}
		if got, want := readUpdateOutput(t, stdout), "teamup: up to date ("+devVersion+")\n"; got != want {
			t.Fatalf("outside project update = %q, want %q", got, want)
		}
	})

	t.Run("missing exact core asset is reported without failing update", func(t *testing.T) {
		selected, err := project.Init(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Chdir(selected.Root)
		olderCore := filepath.Join(work, toolchain.ProgramName("teamup-core-"+stable))
		if err := runInstall([]string{olderCore}); err != nil {
			t.Fatal(err)
		}
		omitDevCore.Store(true)
		defer omitDevCore.Store(false)
		command := exec.CommandContext(t.Context(), target, "update")
		var stderr bytes.Buffer
		command.Stderr = &stderr
		output, err := command.Output()
		want := fmt.Sprintf("teamup: up to date (%s)\ncore: no dev release for this computer\n", devVersion)
		if err != nil || string(output) != want || stderr.Len() != 0 {
			t.Fatalf("update = %v, stdout = %q, stderr = %q, want stdout %q", err, output, &stderr, want)
		}
		doc, err := toolchain.Read(selected.Root)
		if err != nil || doc.Core.Version != stable {
			t.Fatalf("core pin changed: %+v, %v", doc.Core, err)
		}
	})

	t.Run("setup uses the dev launcher release despite a newer stable release", func(t *testing.T) {
		failing.Store(true)
		defer failing.Store(false)
		if err := writeChannel("stable"); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		launcher := filepath.Join(work, toolchain.ProgramName("teamup-"+devVersion))
		command := exec.CommandContext(t.Context(), launcher, "setup", "--plugins", "webui", "--connect", "none", "--yes")
		command.Dir = root
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("setup with a dev launcher: %v\n%s", err, output)
		}
		t.Cleanup(func() {
			stop := exec.Command(launcher, "stop", "--force")
			stop.Dir = root
			if output, err := stop.CombinedOutput(); err != nil {
				t.Errorf("stop fixture room: %v\n%s", err, output)
			}
		})
		doc, err := toolchain.Read(root)
		if err != nil || doc.Core.Version != devVersion || doc.Plugins["teamup.webui"].Version != devVersion {
			t.Fatalf("setup pinned %+v, %v", doc, err)
		}
	})

	t.Run("parent exit interrupts the active and remaining parts", func(t *testing.T) {
		selected, err := project.Init(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pinUpdateParts(t, selected, "teamup.session-manager", "teamup.webui")
		t.Setenv("TEAMUP_RELEASE_API_BASE", server.URL+"/lock-check")
		manager := filepath.Join(work, toolchain.ProgramName("teamup-"+devVersion))
		testUpdateParentDeath(t, manager, selected, requestStarted, finishRequest)
	})

	t.Run("replacing the launcher with an older release keeps the remaining update in this process", func(t *testing.T) {
		t.Setenv("TEAMUP_TEST_UPDATE_LEGACY", "1")
		stableManager := "teamup_" + stable + "_" + platform + ".tar.gz"
		stableCore := "teamup-core_" + stable + "_" + platform + ".tar.gz"
		files[stableManager] = tarGz(t, legacyLauncher, toolchain.ProgramName("teamup"))
		sums[stable] = fmt.Sprintf("%x  %s\n%x  %s\n", sha256.Sum256(files[stableManager]), stableManager, sha256.Sum256(files[stableCore]), stableCore)

		checkRemainingParts(t, "teamup: "+devVersion+" → "+stable)
		requirePublishedUpdateStub(t, target, legacyLauncher)
	})
}

// The fixture process owns the parent ends of the pipes. Killing it gives
// the real launcher the same pipe failure as killing an update parent, while
// the test can still collect the launcher's exit status.
func TestUpdateHandoverPipeOwner(t *testing.T) {
	if os.Getenv("TEAMUP_TEST_HANDOVER_OWNER") != "1" {
		return
	}
	grant, err := inheritedUpdatePipe("TEAMUP_TEST_HANDOVER_GRANT")
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Close()
	request, err := inheritedUpdatePipe("TEAMUP_TEST_HANDOVER_REQUEST")
	if err != nil {
		t.Fatal(err)
	}
	defer request.Close()
	selected, err := currentProject()
	if err != nil {
		t.Fatal(err)
	}
	release, err := acquireProject(selected)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := io.WriteString(grant, "dev\n"); err != nil {
		t.Fatal(err)
	}
	serveUpdateHandover(request, grant)
}

func testUpdateParentDeath(t *testing.T, manager string, selected project.Project, requestStarted, finishRequest chan struct{}) {
	t.Helper()
	var resumeRequest sync.Once
	resume := func() { resumeRequest.Do(func() { close(finishRequest) }) }
	defer resume()
	grantRead, grantWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer grantRead.Close()
	defer grantWrite.Close()
	requestRead, requestWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer requestRead.Close()
	defer requestWrite.Close()
	fixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	parent := exec.CommandContext(ctx, fixture, "-test.run=^TestUpdateHandoverPipeOwner$")
	parent.Dir = selected.Root
	parent.Env = append(parent.Environ(), "TEAMUP_TEST_HANDOVER_OWNER=1")
	parent.Stderr = os.Stderr
	if err := parentexit.Inherit(parent, grantWrite, "TEAMUP_TEST_HANDOVER_GRANT"); err != nil {
		t.Fatal(err)
	}
	if err := parentexit.Inherit(parent, requestRead, "TEAMUP_TEST_HANDOVER_REQUEST"); err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	parentWaited := false
	defer func() {
		if !parentWaited {
			_ = parent.Process.Kill()
			_ = parent.Wait()
		}
	}()
	_ = grantWrite.Close()
	_ = requestRead.Close()

	child := exec.CommandContext(ctx, manager, "update", continueUpdateArg)
	child.Dir = selected.Root
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	if err := parentexit.Inherit(child, grantRead, updateHandoverFD); err != nil {
		t.Fatal(err)
	}
	if err := parentexit.Inherit(child, requestWrite, updateHandoverRequestFD); err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	_ = grantRead.Close()
	_ = requestWrite.Close()
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	select {
	case <-requestStarted:
	case err := <-done:
		t.Fatalf("continuation exited before pausing in the release request: %v\n%s%s", err, &stdout, &stderr)
	case <-ctx.Done():
		t.Fatal("continuation never reached the paused release request")
	}
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	parentWaited = true
	// Let the paused request return only after the lock and pipe owner died.
	resume()

	err = <-done
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("interrupted child exit = %v, want 1\n%s%s", err, &stdout, &stderr)
	}
	const want = "core: the update was interrupted; run teamup update again\n" +
		"teamup.session-manager: the update was interrupted; run teamup update again\n" +
		"teamup.webui: the update was interrupted; run teamup update again\n"
	if got := stderr.String(); got != want || stdout.Len() != 0 {
		t.Fatalf("interrupted child stdout = %q, stderr = %q, want only %q on stderr", &stdout, got, want)
	}
	select {
	case <-requestStarted:
		t.Fatal("child started another release request after its parent died")
	default:
	}
	doc, err := toolchain.Read(selected.Root)
	if err != nil || doc.Core.Version != "1.0.0" ||
		doc.Plugins["teamup.session-manager"].Version != "1.0.0" || doc.Plugins["teamup.webui"].Version != "1.0.0" {
		t.Fatalf("interrupted update changed the project selection: %+v, %v", doc, err)
	}
}

func trustUpdateReleaseFixture(t *testing.T, server *httptest.Server) {
	t.Helper()
	trustServer(t, server)
	t.Setenv("TEAMUP_TEST_UPDATE_CA", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))
}

// updateReleaseTLSOverlay equips the versioned test launchers with the fake
// release server's certificate. Trust in the parent's transport is local to
// its process, and Windows does not use SSL_CERT_FILE for system roots.
func updateReleaseTLSOverlay(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	source, overlay := filepath.Join(dir, "trust.go"), filepath.Join(dir, "overlay.json")
	const trust = `package main
import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
)
func init() {
	if certificate := os.Getenv("TEAMUP_TEST_UPDATE_CA"); certificate != "" {
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(certificate)) {
			panic("invalid test release certificate")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{RootCAs: roots}
		http.DefaultTransport = transport
	}
}
`
	if err := os.WriteFile(source, []byte(trust), 0600); err != nil {
		t.Fatal(err)
	}
	virtual, err := filepath.Abs("update_release_fixture.go")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]map[string]string{"Replace": {virtual: source}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return overlay
}

func updateWebUIArchive(t *testing.T, version string) []byte {
	t.Helper()
	program := toolchain.ProgramName("teamup-webui")
	_, manifest := sourceBundleFixture(t, fmt.Sprintf(`"executable": %q`, program))
	manifest = strings.NewReplacer("teamup.fixture", "teamup.webui", "teamup-fixture", program, "0.1.0-dev", version).Replace(manifest)
	dir := t.TempDir()
	entries := map[string]string{}
	for name, body := range map[string]string{"manifest.json": manifest, program: "test binary", "THIRD_PARTY_NOTICES.txt": "notices\n"} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		entries[path.Join("teamup-webui_"+version, name)] = file
	}
	return tarGzEntries(t, entries)
}
