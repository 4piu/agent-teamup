package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/toolchain"
	"golang.org/x/sys/windows"
)

func TestWebStartSurvivesLauncherInRestrictedWindowsJob(t *testing.T) {
	selected := webTestProject(t)
	installWebJobFixture(t, selected)

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	launcher := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWebJobLauncher$")
	launcher.Env = append(os.Environ(), "TEAMUP_TEST_WEB_JOB_LAUNCHER=1", "TEAMUP_TEST_WEB_JOB_CORE="+os.Getenv(commandFixtureEnv), commandFixtureEnv+"=")
	input, err := launcher.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	var output bytes.Buffer
	launcher.Stdout, launcher.Stderr = &output, &output
	if err := launcher.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if launcher.ProcessState == nil {
			cancel()
			_ = launcher.Wait()
		}
	}()
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(launcher.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		t.Fatal(err)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := launcher.Wait(); err != nil {
		t.Fatalf("web start launcher: %v\n%s", err, &output)
	}
	lines := strings.Split(output.String(), "\n")
	const notice = "It stops when the program that started this command ends, because Windows keeps them together here."
	if len(lines) < 4 || !strings.HasPrefix(lines[2], "Pairing code: 4F7K-Q92D (until ") || lines[3] != notice {
		t.Fatalf("expected the notice immediately after the pairing code, got:\n%s", &output)
	}

	held, status, err := webserver.Inspect(selected.Root, selected.Binding.ProjectID)
	if err != nil || !held || status == nil {
		t.Fatalf("after launcher exited: held=%v status=%+v error=%v", held, status, err)
	}
	server, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(status.PID))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(server)
	if state, err := windows.WaitForSingleObject(server, 0); state != uint32(windows.WAIT_TIMEOUT) || err != nil {
		t.Fatalf("server exited with its launcher: wait=%d error=%v", state, err)
	}

	webTestCommand(t, 0, "Web page server stopped.\n", "", "stop")
	webTestCommand(t, 0, "Web page server: stopped\n", "", "status")
	if state, err := windows.WaitForSingleObject(server, 5000); state != windows.WAIT_OBJECT_0 || err != nil {
		t.Fatalf("web stop left the server alive: wait=%d error=%v", state, err)
	}
}

func installWebJobFixture(t *testing.T, selected project.Project) {
	t.Helper()
	root := selected.Root
	endpoint, err := localruntime.Endpoint(selected.Binding.ProjectID, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	identity := buildinfo.Current()
	core := corePath(root)
	copyTestCommand(t, core, commandFixture{Cases: []commandFixtureCase{
		{Contains: "version --json", Output: webJobJSON(t, identity)},
		{Contains: "__management info", Output: webJobJSON(t, management.CurrentCore(plugins.PluginProtocolVersion))},
		{Contains: "server ensure --json", Output: webJobJSON(t, webRoomEndpoint{ProjectID: selected.Binding.ProjectID, SocketPath: endpoint})},
	}, Exit: 1})

	const id = "teamup.webui"
	relativeManifest := ".teamup/programs/plugins/" + id + "/" + identity.Version + "/fixture/manifest.json"
	manifestPath := filepath.Join(root, filepath.FromSlash(relativeManifest))
	bundle := filepath.Dir(manifestPath)
	plugin := filepath.Join(bundle, "teamup-webui.exe")
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(core, plugin); err != nil {
		t.Fatal(err)
	}
	manifest := webJobJSON(t, map[string]any{
		"manifest_version": 2, "plugin_id": id, "component_kind": "client",
		"display_name": "Web UI fixture", "plugin_version": identity.Version,
		"protocol":   map[string]int{"min": 2, "max": 2},
		"entrypoint": map[string]any{"executable": "teamup-webui.exe", "arguments": []string{"-test.run=^TestWebJobServer$", "--", "web-job-server"}},
		"operations": []any{}, "resource_disclosures": map[string]string{"files": "Project-local status fixture"},
	})
	if err := os.WriteFile(manifestPath, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	digests := make([]string, 0, 3)
	for _, path := range []string{core, plugin, manifestPath} {
		digest, err := toolchain.SHA256File(path)
		if err != nil {
			t.Fatal(err)
		}
		digests = append(digests, digest)
	}
	bundleDigest, err := toolchain.BundleDigest(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := toolchain.Create(root, toolchain.Document{
		FormatVersion: toolchain.FormatVersion, Platform: toolchain.Platform,
		Core: toolchain.Core{Source: "dir", SourceRef: root, Version: identity.Version, Commit: identity.Commit, BuildTime: identity.BuildTime, ExecutableSHA256: digests[0]},
		Plugins: map[string]toolchain.Plugin{id: {
			Source: "local", SourceRef: bundle, Version: identity.Version, Revision: 1, Manifest: relativeManifest,
			ManifestSHA256: digests[2], ExecutableSHA256: digests[1], BundleSHA256: bundleDigest,
		}},
		PluginRevisions: map[string]int64{id: 1},
	}); err != nil {
		t.Fatal(err)
	}
}

func webJobJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestWebJobLauncher(t *testing.T) {
	if os.Getenv("TEAMUP_TEST_WEB_JOB_LAUNCHER") != "1" {
		t.Skip("subprocess helper")
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
	t.Setenv(commandFixtureEnv, os.Getenv("TEAMUP_TEST_WEB_JOB_CORE"))
	os.Exit(runWebCommand([]string{"start"}, os.Stdout, os.Stderr))
}

func TestWebJobServer(t *testing.T) {
	if os.Args[len(os.Args)-1] != "web-job-server" {
		t.Skip("subprocess helper")
	}
	fd, err := strconv.ParseUint(os.Getenv(plugins.ClientBootstrapFDEnvironment), 10, 64)
	if err != nil || fd == 0 {
		t.Fatalf("invalid Web UI bootstrap handle: %d, %v", fd, err)
	}
	read := os.NewFile(uintptr(fd), "bootstrap")
	var bootstrap struct {
		ProjectRoot string `json:"project_root"`
		ProjectID   string `json:"project_id"`
	}
	if err := errors.Join(json.NewDecoder(read).Decode(&bootstrap), read.Close()); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("TEAMUP_WEBUI_BACKGROUND") != "1" || os.Getenv("TEAMUP_WEBUI_NO_BROWSER") != "1" {
		t.Fatal("missing background launch environment")
	}
	lockDirectory, err := localruntime.PrepareProjectLocks(bootstrap.ProjectRoot, bootstrap.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := localruntime.TryAcquireLifecycleLock(filepath.Join(lockDirectory, "webui-server.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	directory := webserver.DataDirectory(bootstrap.ProjectRoot)
	for _, path := range []string{filepath.Dir(filepath.Dir(directory)), filepath.Dir(directory), directory} {
		if err := project.MakePrivateDirectory(path); err != nil {
			t.Fatal(err)
		}
	}
	publication, err := webserver.AcquireStatusLock(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	defer publication.Release()
	now := time.Now().UTC()
	document := webserver.Document{
		FormatVersion: 1, PID: os.Getpid(), Listen: "127.0.0.1:8123", Address: "http://127.0.0.1:8123/",
		StartedAt: now, Pairing: webserver.Pairing{State: "code", Code: "4F7KQ92D", Until: now.Add(time.Minute)},
	}
	if err := webserver.WriteStatus(directory, document); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(filepath.Join(directory, webserver.StatusFile))

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			stop, err := webserver.ConsumeStop(directory, document.Generation())
			if err != nil {
				t.Fatal(err)
			}
			if stop {
				return
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
