package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/buildinfo"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/management"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	"github.com/4piu/agent-teamup/internal/project"
)

func webTestProject(t *testing.T) project.Project {
	t.Helper()
	selected, err := project.Init(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(selected.Root)
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", t.TempDir())
	}
	return selected
}

func webTestCommand(t *testing.T, code int, output, diagnostic string, args ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if got := runWebCommand(args, &stdout, &stderr); got != code || stdout.String() != output || stderr.String() != diagnostic {
		t.Errorf("web %v: exit %d, stdout %q, stderr %q; want %d, %q, %q", args, got, &stdout, &stderr, code, output, diagnostic)
	}
}

func TestWebCommandUsage(t *testing.T) {
	webTestCommand(t, 2, "", "usage: teamup web start | stop | status [--json]\n")
	webTestCommand(t, 2, "", "usage: teamup web stop\n", "stop", "--json")
	webTestCommand(t, 2, "", "usage: teamup web status [--json]\n", "status", "--json", "--json")
	for _, arguments := range [][]string{{"--listen"}, {"--listen", "oops"}, {"--listen=127.0.0.1:0", "--listen=127.0.0.1:0"}, {"--public-url", "ftp://example.com"}, {"--bogus", "value"}} {
		var stdout, stderr bytes.Buffer
		if got := runWebCommand(append([]string{"start"}, arguments...), &stdout, &stderr); got != 2 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Errorf("web start %v: exit %d, stdout %q, stderr %q", arguments, got, &stdout, &stderr)
		}
	}
}

func TestWebStartReportsInvalidReleaseChannelBeforeMoving(t *testing.T) {
	webTestProject(t)
	settings := useTestConfig(t)
	if err := writeChannel("stable"); err != nil {
		t.Fatal(err)
	}
	original := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = original })
	buildinfo.Version = "1.1.0"
	versionJSON, err := json.Marshal(buildinfo.Current())
	if err != nil {
		t.Fatal(err)
	}
	probe, err := json.Marshal(management.CurrentCore(plugins.PluginProtocolVersion))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	core := filepath.Join(dir, programName("teamup-core"))
	copyTestCommand(t, core, commandFixture{Default: string(probe), Cases: []commandFixtureCase{
		{Contains: "version --json", Output: string(versionJSON)},
	}})
	webUI := filepath.Join(dir, "webui.tar.gz")
	if err := os.WriteFile(webUI, updateWebUIArchive(t, buildinfo.Version), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{core, webUI} {
		if err := runInstall([]string{path}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(settings, []byte(`{"channel":"bogus"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	buildinfo.Version = "1.2.0"
	webTestCommand(t, 4, "", "teamup: "+settings+": channel must be stable or dev\n", "start")
}

func TestWebStatusAndLifecycleCommands(t *testing.T) {
	selected := webTestProject(t)
	directory := webserver.DataDirectory(selected.Root)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	lockDirectory := directory
	if runtime.GOOS == "windows" {
		var err error
		lockDirectory, err = localruntime.PrepareProjectLocks(selected.Root, selected.Binding.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
	}
	lockPath := filepath.Join(lockDirectory, "webui-server.lock")
	lock, err := localruntime.TryAcquireLifecycleLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if lock != nil {
			_ = lock.Release()
		}
	})

	webTestCommand(t, 0, "Web page server: starting\n", "", "status")
	webTestCommand(t, 0, "{\"state\":\"starting\"}\n", "", "status", "--json")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := awaitWebAddress(cancelled, selected); err == nil || err.Error() != webStarting {
		t.Fatalf("wait on held lock without status: %v", err)
	}
	var stdout bytes.Buffer
	if err := stopWebServer(cancelled, &stdout, selected); err == nil || err.Error() != webStopTimeout || stdout.Len() != 0 {
		t.Fatalf("stop on held lock without status: %v, %q", err, &stdout)
	}

	const address = "https://example.com/teamup/"
	until := time.Date(2026, 12, 10, 11, 12, 13, 0, time.FixedZone("west", -5*60*60))
	document := webserver.Document{FormatVersion: 1, PID: os.Getpid(), Listen: "127.0.0.1:8123",
		Address: address, StartedAt: until.Add(-time.Minute)}
	crashedStatusLock, err := webserver.AcquireStatusLock(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	crashed := document
	crashed.StartedAt = document.StartedAt.Add(-time.Hour)
	crashed.Pairing = webserver.Pairing{State: "code", Code: "4F7KQ92D", Until: crashed.StartedAt.Add(time.Minute)}
	if err := errors.Join(webserver.WriteStatus(directory, crashed), crashedStatusLock.Release()); err != nil {
		t.Fatal(err)
	}
	webTestCommand(t, 0, "{\"state\":\"starting\"}\n", "", "status", "--json")
	if err := os.Remove(filepath.Join(directory, webserver.StatusFile)); err != nil {
		t.Fatal(err)
	}
	statusLock, err := webserver.AcquireStatusLock(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = statusLock.Release() })
	for _, pairing := range []struct {
		state string
		code  string
		text  string
		json  string
	}{
		{"code", "4F7KQ92D", "Pairing code: 4F7K-Q92D (until " + until.Local().Format("15:04:05") + ")", `"state":"code","code":"4F7K-Q92D"`},
		{"locked", "", "Pairing: locked until " + until.Local().Format("15:04:05"), `"state":"locked"`},
		{"unavailable", "", "Pairing: unavailable until " + until.Local().Format("15:04:05"), `"state":"unavailable"`},
	} {
		document.Pairing = webserver.Pairing{State: pairing.state, Code: pairing.code, Until: until}
		if err := webserver.WriteStatus(directory, document); err != nil {
			t.Fatal(err)
		}
		webTestCommand(t, 0, "Web page server: running\nListening on 127.0.0.1:8123\nAddress: "+address+"\n"+pairing.text+"\n", "", "status")
		webTestCommand(t, 0, `{"state":"running","address":"`+address+`","addresses":["`+address+`"],"listen":"127.0.0.1:8123","pairing":{`+pairing.json+`,"until":"2026-12-10T16:12:13Z"}}`+"\n", "", "status", "--json")
	}

	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	statusPath := filepath.Join(directory, webserver.StatusFile)
	for _, invalid := range []string{
		strings.Replace(string(raw), `"pid":`, `"PID":`, 1),
		strings.Replace(string(raw), `"state":`, `"code":"","state":`, 1),
		strings.Repeat(" ", 4097) + string(raw),
		string(raw) + "{}",
	} {
		if err := os.WriteFile(statusPath, []byte(invalid), 0o600); err != nil {
			t.Fatal(err)
		}
		webTestCommand(t, 0, "{\"state\":\"starting\"}\n", "", "status", "--json")
	}
	if err := webserver.WriteStatus(directory, document); err != nil {
		t.Fatal(err)
	}
	webTestCommand(t, 1, "", "The web page server is already running at "+address+".\n", "start")
	for _, browser := range []struct {
		options bool
		err     error
		text    string
	}{
		{false, nil, "Opened " + address + " in your browser.\n"},
		{false, errors.New("no browser"), "Couldn't open a browser here. Open " + address + " yourself.\n"},
		{true, nil, ""},
	} {
		stdout.Reset()
		calls := 0
		handled, err := openRunningWebUI(t.Context(), &stdout, selected, browser.options, func(_ context.Context, target string) error {
			calls++
			if target != address {
				t.Errorf("open target %q, want %q", target, address)
			}
			return browser.err
		})
		if !handled || stdout.String() != browser.text {
			t.Errorf("open: handled %v, stdout %q", handled, &stdout)
		}
		if browser.options {
			if err == nil || err.Error() != webAddressChange || calls != 0 {
				t.Errorf("open with address options: %v, %d calls", err, calls)
			}
		} else if err != nil || calls != 1 {
			t.Errorf("open: %v, %d calls", err, calls)
		}
	}

	ctx, cancelStop := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelStop()
	serverDone := make(chan error, 1)
	activeLock := lock
	go func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				serverDone <- ctx.Err()
				return
			case <-ticker.C:
				stop, err := webserver.ConsumeStop(directory, document.Generation())
				if stop {
					serverDone <- errors.Join(statusLock.Release(), activeLock.Release())
					return
				}
				if err != nil {
					serverDone <- err
					return
				}
			}
		}
	}()
	stdout.Reset()
	stopErr := stopWebServer(ctx, &stdout, selected)
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
	lock = nil
	if stopErr != nil || stdout.String() != webStopped+"\n" {
		t.Fatalf("stop: %v, %q", stopErr, &stdout)
	}
	if _, err := os.Stat(filepath.Join(directory, webserver.StatusFile)); err != nil {
		t.Fatalf("reader removed stale document: %v", err)
	}
	webTestCommand(t, 0, "Web page server: stopped\n", "", "status")
	webTestCommand(t, 0, "{\"state\":\"stopped\"}\n", "", "status", "--json")
	webTestCommand(t, 0, "The web page server isn't running.\n", "", "stop")
	webTestCommand(t, 1, "", "The Web UI isn't installed. Install it with: teamup install webui@latest\n", "start")
}
