//go:build linux && acceptance

package conformance

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/packageacquire"
	"golang.org/x/sys/unix"
)

const webServerCode = `[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}`

var (
	webStartLines     = regexp.MustCompile(`^Web page server started\.\nListening on 127\.0\.0\.1:[0-9]+\.\nAddress: (http://127\.0\.0\.1:[0-9]+/)\nPairing code: (` + webServerCode + `) \(until ([0-9]{2}:[0-9]{2}:[0-9]{2})\)(?:\n|$)`)
	webForegroundLine = regexp.MustCompile(`Teamup Web UI: (http://127\.0\.0\.1:[0-9]+/) · pairing code (` + webServerCode + `) \(until [0-9]{2}:[0-9]{2}:[0-9]{2}\)`)
)

type webServerFile struct {
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
	Address   string `json:"address"`
	Listen    string `json:"listen"`
	Pairing   struct {
		State string    `json:"state"`
		Code  string    `json:"code"`
		Until time.Time `json:"until"`
	} `json:"pairing"`
}

func TestWebServerTerminalLifecycle(t *testing.T) {
	harness := newConformanceHarness(t)
	harness.env = replaceEnvironment(harness.env, "TEAMUP_TEST_IDLE_TIMEOUT=30s", "TERM=dumb")
	bundle := filepath.Join(harness.root, "webui")
	bin := filepath.Join(harness.root, "bin")
	for _, dir := range []string{bundle, bin} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	buildBinary(t, "../plugins/webui", filepath.Join(bundle, "teamup-webui"), "./cmd/teamup-webui")
	manifest := filepath.Join(bundle, "manifest.json")
	installRootlessArtifact(t, "../plugins/webui/manifest.json", manifest, 0o600)
	installWebUISettingsFiles(t, bundle)
	openerLog := filepath.Join(environmentValue(harness.env, "XDG_RUNTIME_DIR"), "browser-opened")
	opener := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$XDG_RUNTIME_DIR/browser-opened\"\n"
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte(opener), 0o700); err != nil {
		t.Fatal(err)
	}
	harness.env = replaceEnvironment(harness.env, "PATH="+bin+":"+os.Getenv("PATH"))

	for _, transport := range []string{"local terminal", "localhost SSH"} {
		t.Run(transport, func(t *testing.T) {
			project := harness.project(t, "background-"+strings.ReplaceAll(transport, " ", "-"))
			harness.installBundle(t, project, manifest)
			run := webProjectCommand(harness, project, 20*time.Second)
			t.Cleanup(func() { _, _ = run("web", "stop") })
			if err := os.Remove(openerLog); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}

			command := exec.Command(harness.manager, "web", "start")
			command.Dir, command.Env = project, harness.env
			if transport == "localhost SSH" {
				command = webSSHStartCommand(t, harness, project)
			}
			terminal := startWebTerminal(t, command)
			output := terminal.finish(t)
			if err := terminal.master.Close(); err != nil {
				t.Fatal(err)
			}
			start := webStartLines.FindStringSubmatch(output)
			if start == nil {
				t.Fatalf("web start output after terminal closed: %q", output)
			}
			address, code := start[1], start[2]
			if _, err := os.Stat(openerLog); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("web start must not open a browser, opener log stat: %v", err)
			}
			statusFile := readWebServerFile(t, project)
			if statusFile.Address != address || statusFile.Pairing.Code != strings.ReplaceAll(code, "-", "") {
				t.Fatalf("startup lines and status file disagree: %q, %+v", output, statusFile)
			}
			expectWebCommand(t, run, webStatusText(address, code, start[3]), false, "web", "status")
			expectWebCommand(t, run, "The web page server is already running at "+address+".\n", true, "web", "start")
			expectWebCommand(t, run, "The web page server is already running; stop it first to change its address.\n", true, "open", "--listen", "127.0.0.1:0")
			expectWebCommand(t, run, "Opened "+address+" in your browser.\n", false, "open")
			opened, err := os.ReadFile(openerLog)
			if err != nil || string(opened) != address+"\n" {
				t.Fatalf("open invoked the browser for %q, want one invocation at %q: %v", opened, address, err)
			}
			if after := readWebServerFile(t, project); after.PID != statusFile.PID {
				t.Fatalf("open replaced web server PID %d with %d", statusFile.PID, after.PID)
			}

			pairWebServerBrowser(t, address, code)
			if transport == "local terminal" {
				testWebServerCodeExpiry(t, run, address, code)
			}
			expectWebCommand(t, run, "Web page server stopped.\n", false, "web", "stop")
			assertWebServerClosed(t, project, statusFile.PID)
			expectWebCommand(t, run, "Web page server: stopped\n", false, "web", "status")
			expectWebCommand(t, run, "The web page server isn't running.\n", false, "web", "stop")
			if transport == "local terminal" {
				t.Run("stale stop request", func(t *testing.T) {
					assertWebServerIgnoresStaleStop(t, project, run, statusFile)
				})
			}
		})
	}

	t.Run("foreground interruption", func(t *testing.T) {
		project := harness.project(t, "foreground")
		harness.installBundle(t, project, manifest)
		command := exec.Command(harness.manager, "open")
		command.Dir, command.Env = project, harness.env
		terminal := startWebTerminal(t, command)
		waitWebCondition(t, 15*time.Second, "foreground pairing line", func() bool {
			return webForegroundLine.MatchString(terminal.output.String())
		})
		output := terminal.output.String()
		line := webForegroundLine.FindStringSubmatch(output)
		address, code := line[1], line[2]
		parsed, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		wantLines := []string{
			"Teamup Web UI is listening on " + parsed.Host + ".",
			"A new browser pairs with the current code shown below; paired browsers return without one.",
			"On a remote machine (SSH, VS Code Remote), forward port " + parsed.Port() + " and open " + parsed.Host + "; other host names are refused. To reach it directly, set webui.listen_host (teamup config set webui.listen_host 0.0.0.0).",
			"Press Ctrl-C to stop.",
			line[0],
		}
		remaining := output
		for _, want := range wantLines {
			index := strings.Index(remaining, want)
			if index < 0 {
				t.Errorf("missing or out-of-order foreground line %q in %q", want, output)
				break
			}
			remaining = remaining[index+len(want):]
		}
		var file webServerFile
		var fileErr error
		for deadline := time.Now().Add(2 * time.Second); ; {
			file, fileErr = loadWebServerFile(project)
			if fileErr == nil || !errors.Is(fileErr, os.ErrNotExist) || time.Now().After(deadline) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if fileErr != nil {
			t.Errorf("read foreground status file after pairing line: %v", fileErr)
		} else if file.Address != address || file.Pairing.Code != strings.ReplaceAll(code, "-", "") {
			t.Errorf("foreground terminal and status file disagree: %q, %+v", output, file)
		}
		if _, err := terminal.master.Write([]byte{3}); err != nil {
			t.Fatal(err)
		}
		output = terminal.finish(t)
		stopping := strings.Index(output, "Stopping the Web UI: closing browser connections and the room session...")
		stopped := strings.Index(output, "Web UI stopped.")
		if stopping < 0 || stopped <= stopping {
			t.Errorf("missing or out-of-order foreground shutdown lines: %q", output)
		}
		if fileErr == nil {
			assertWebServerClosed(t, project, file.PID)
		}
	})

	t.Run("delete after checking updates and stopping the web server", func(t *testing.T) {
		project := harness.project(t, "delete-after-web-stop")
		harness.installBundle(t, project, manifest)
		state := filepath.Join(project, ".teamup")
		cache := filepath.Join(state, "run", "update-check.json")
		if _, err := os.Lstat(cache); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("before checking updates, update cache lstat: %v", err)
		}

		const releaseVersion = "1.2.3"
		releases := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/releases" {
				http.NotFound(w, r)
				return
			}
			archive := "teamup-core_" + releaseVersion + "_" + packageacquire.Platform() + ".tar.gz"
			origin := "https://" + r.Host
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"tag_name":%q,"assets":[{"name":%q,"browser_download_url":%q},{"name":"SHA256SUMS","browser_download_url":%q}]}]`,
				"v"+releaseVersion, archive, origin+"/"+archive, origin+"/SHA256SUMS")
		}))
		t.Cleanup(releases.Close)
		certificate := filepath.Join(harness.root, "release-test-ca.pem")
		if err := os.WriteFile(certificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: releases.Certificate().Raw}), 0o600); err != nil {
			t.Fatal(err)
		}
		releaseHarness := *harness
		releaseHarness.env = replaceEnvironment(harness.env, "TEAMUP_RELEASE_API_BASE="+releases.URL+"/releases", "SSL_CERT_FILE="+certificate)
		run := webProjectCommand(&releaseHarness, project, 20*time.Second)

		output, err := run("status", "--json")
		if err != nil {
			t.Fatalf("teamup status --json: %v\n%s", err, output)
		}
		data, err := os.ReadFile(cache)
		if err != nil {
			t.Fatalf("read cache after teamup status --json: %v\n%s", err, output)
		}
		var checked struct {
			Newest map[string]string `json:"newest"`
		}
		if err := json.Unmarshal(data, &checked); err != nil || checked.Newest["core"] != releaseVersion {
			t.Fatalf("update check did not cache core %s: %s (%v)", releaseVersion, data, err)
		}
		t.Logf("teamup status cached core release %s", releaseVersion)

		output, err = run("web", "start", "--listen", "127.0.0.1:0")
		if err != nil || !webStartLines.Match(output) {
			t.Fatalf("teamup web start: %v\n%s", err, output)
		}
		t.Cleanup(func() {
			if _, err := os.Lstat(state); err == nil {
				_, _ = run("web", "stop")
			}
		})
		statusFile := readWebServerFile(t, project)
		expectWebCommand(t, run, "Web page server stopped.\n", false, "web", "stop")
		assertWebServerClosed(t, project, statusFile.PID)
		t.Log("teamup web start and web stop completed")

		output, err = run("delete", "--yes")
		if err != nil {
			t.Fatalf("teamup delete --yes: %v\n%s", err, output)
		}
		if _, err := os.Lstat(state); !errors.Is(err, os.ErrNotExist) {
			_, cacheErr := os.Lstat(cache)
			t.Fatalf("teamup delete --yes left .teamup (lstat: %v, update cache lstat: %v)\n%s", err, cacheErr, output)
		}
	})
}

func webProjectCommand(harness *conformanceHarness, project string, timeout time.Duration) func(...string) ([]byte, error) {
	return func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		command := exec.CommandContext(ctx, harness.manager, args...)
		command.Dir, command.Env = project, harness.env
		return command.CombinedOutput()
	}
}

func expectWebCommand(t *testing.T, run func(...string) ([]byte, error), want string, refusal bool, args ...string) {
	t.Helper()
	output, err := run(args...)
	var exit *exec.ExitError
	correctExit := err == nil
	if refusal {
		correctExit = errors.As(err, &exit) && exit.ExitCode() == 1
	}
	if !correctExit || string(output) != want {
		t.Fatalf("teamup %v: exit=%v, output=%q, want %q (refusal=%v)", args, err, output, want, refusal)
	}
}

func webServerDirectory(project string) string {
	return filepath.Join(project, ".teamup", "data", "plugins", "teamup.webui")
}

func loadWebServerFile(project string) (webServerFile, error) {
	var record webServerFile
	data, err := os.ReadFile(filepath.Join(webServerDirectory(project), "server.json"))
	if err != nil {
		return record, err
	}
	if err := json.Unmarshal(data, &record); err != nil {
		return record, err
	}
	_, startedErr := time.Parse(time.RFC3339, record.StartedAt)
	if record.PID <= 0 || startedErr != nil || record.Address == "" || record.Listen == "" || record.Pairing.State != "code" || record.Pairing.Code == "" || record.Pairing.Until.IsZero() {
		return record, fmt.Errorf("incomplete running server record: %+v", record)
	}
	return record, nil
}

func readWebServerFile(t *testing.T, project string) webServerFile {
	t.Helper()
	record, err := loadWebServerFile(project)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func assertWebServerIgnoresStaleStop(t *testing.T, project string, run func(...string) ([]byte, error), stopped webServerFile) {
	t.Helper()
	requestPath := filepath.Join(webServerDirectory(project), "stop-request.json")
	request, err := os.CreateTemp(filepath.Dir(requestPath), ".stop-request-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(request.Name())
	payload := struct {
		FormatVersion int    `json:"format_version"`
		PID           int    `json:"pid"`
		StartedAt     string `json:"started_at"`
	}{FormatVersion: 1, PID: stopped.PID, StartedAt: stopped.StartedAt}
	writeErr := json.NewEncoder(request).Encode(payload)
	if err := errors.Join(writeErr, request.Close()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(request.Name(), requestPath); err != nil {
		t.Fatal(err)
	}

	output, err := run("web", "start")
	if err != nil {
		t.Fatalf("start with an old generation's stop request: %v: %s", err, output)
	}
	start := webStartLines.FindStringSubmatch(string(output))
	if start == nil {
		t.Fatalf("start with a stale request printed %q", output)
	}
	waitWebCondition(t, 3*time.Second, "stale stop request removal", func() bool {
		_, err := os.Stat(requestPath)
		return errors.Is(err, os.ErrNotExist)
	})
	replacement := readWebServerFile(t, project)
	if replacement.PID == stopped.PID && replacement.StartedAt == stopped.StartedAt {
		t.Fatalf("server generation after restart still matches the stale request: %+v", payload)
	}
	address, code := start[1], start[2]
	expectWebCommand(t, run, webStatusText(address, code, start[3]), false, "web", "status")
	pairWebServerBrowser(t, address, code)
	expectWebCommand(t, run, "Web page server stopped.\n", false, "web", "stop")
	assertWebServerClosed(t, project, replacement.PID)
	if _, err := os.Stat(requestPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stop request after shutdown: %v, want absent", err)
	}
}

func assertWebServerClosed(t *testing.T, project string, pid int) {
	t.Helper()
	waitWebCondition(t, 3*time.Second, "web server process exit", func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
	directory := webServerDirectory(project)
	if _, err := os.Stat(filepath.Join(directory, "server.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("server.json after shutdown: %v, want absent", err)
	}
	lock, err := os.OpenFile(filepath.Join(directory, "webui-server.lock"), os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Errorf("web server lock unavailable after shutdown: %v", err)
	}
}

func pairWebServerBrowser(t *testing.T, address, code string) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	origin := strings.TrimSuffix(address, "/")
	payload, err := json.Marshal(map[string]string{"name": "Terminal acceptance browser", "code": code})
	if err != nil {
		t.Fatal(err)
	}
	response := webUIRequest(t, client, http.MethodPost, origin+"/pair", "", payload, map[string]string{
		"Origin": origin, "Content-Type": "application/json",
	})
	body := readWebUIBody(t, response)
	var pair struct {
		ClientID string `json:"client_id"`
		Path     string `json:"authenticated_path"`
	}
	if response.StatusCode != http.StatusOK || json.Unmarshal(body, &pair) != nil || pair.ClientID == "" || !strings.HasPrefix(pair.Path, "/c/") {
		t.Fatalf("browser pairing: HTTP %d, body=%s", response.StatusCode, body)
	}
	activateWebUIBrowser(t, client, origin+strings.TrimSuffix(pair.Path, "/"), origin)
}

func testWebServerCodeExpiry(t *testing.T, run func(...string) ([]byte, error), address, consumedCode string) {
	t.Helper()
	var state struct {
		State   string `json:"state"`
		Address string `json:"address"`
		Listen  string `json:"listen"`
		Pairing struct {
			State string    `json:"state"`
			Code  string    `json:"code"`
			Until time.Time `json:"until"`
		} `json:"pairing"`
	}
	readCode := func() (string, time.Time) {
		t.Helper()
		output, err := run("web", "status", "--json")
		if err != nil {
			t.Fatalf("web status --json: %v: %s", err, output)
		}
		if err := json.Unmarshal(output, &state); err != nil {
			t.Fatalf("web status --json: %v: %s", err, output)
		}
		if state.State != "running" || state.Address != address || state.Listen != strings.TrimPrefix(strings.TrimSuffix(address, "/"), "http://") ||
			state.Pairing.State != "code" || !regexp.MustCompile("^"+webServerCode+"$").MatchString(state.Pairing.Code) || state.Pairing.Until.IsZero() {
			t.Fatalf("expected a running server with a pairing code: %s", output)
		}
		return state.Pairing.Code, state.Pairing.Until
	}
	code, until := readCode()
	if code == consumedCode {
		t.Fatal("successful pairing left the consumed code in web status")
	}
	if duration := time.Until(until); duration < 9*time.Minute+50*time.Second || duration > 10*time.Minute {
		t.Fatalf("new pairing code expires in %s, want 10 minutes", duration)
	}
	time.Sleep(time.Until(until))
	var newCode string
	var newUntil time.Time
	waitWebCondition(t, 15*time.Second, "new pairing code after expiry", func() bool {
		newCode, newUntil = readCode()
		return newCode != code && newUntil.After(until)
	})
	expectWebCommand(t, run, webStatusText(address, newCode, newUntil.Local().Format("15:04:05")), false, "web", "status")
}

// webStatusText is `web status` for a running page on 127.0.0.1: the listener,
// its one address and the pairing code.
func webStatusText(address, code, until string) string {
	listen := strings.TrimSuffix(strings.TrimPrefix(address, "http://"), "/")
	return "Web page server: running\nListening on " + listen + ".\nAddress: " + address + "\nPairing code: " + code + " (until " + until + ")\n"
}

func waitWebCondition(t *testing.T, timeout time.Duration, condition string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", condition)
}

type webTerminal struct {
	master  *os.File
	output  syncedOutput
	exit    chan error
	drained chan struct{}
}

func startWebTerminal(t *testing.T, command *exec.Cmd) *webTerminal {
	t.Helper()
	masterFD, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	terminal := &webTerminal{master: os.NewFile(uintptr(masterFD), "/dev/ptmx"), exit: make(chan error, 1), drained: make(chan struct{})}
	t.Cleanup(func() { _ = terminal.master.Close() })
	if err := unix.IoctlSetPointerInt(masterFD, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	index, err := unix.IoctlGetInt(masterFD, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", index), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = io.Copy(&terminal.output, terminal.master)
		close(terminal.drained)
	}()
	go func() {
		terminal.exit <- command.Wait()
		close(terminal.exit)
	}()
	t.Cleanup(func() {
		_ = terminal.master.Close()
		select {
		case <-terminal.exit:
		case <-time.After(2 * time.Second):
			_ = command.Process.Kill()
			<-terminal.exit
		}
		<-terminal.drained
	})
	return terminal
}

func (terminal *webTerminal) finish(t *testing.T) string {
	t.Helper()
	select {
	case err := <-terminal.exit:
		select {
		case <-terminal.drained:
		case <-time.After(3 * time.Second):
			t.Fatalf("terminal still in use after command exited: %s", terminal.output.String())
		}
		if err != nil {
			t.Fatalf("terminal command exited with %v: %s", err, terminal.output.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("terminal command did not exit: %s", terminal.output.String())
	}
	return strings.ReplaceAll(terminal.output.String(), "\r\n", "\n")
}

// webSSHStartCommand uses a private OpenSSH server so the case never depends
// on the workstation's SSH daemon, keys, agent or known_hosts.
func webSSHStartCommand(t *testing.T, harness *conformanceHarness, project string) *exec.Cmd {
	t.Helper()
	return privateSSHCommand(t, harness, project, false, "web", "start")
}

func privateSSHCommand(t *testing.T, harness *conformanceHarness, project string, terminal bool, arguments ...string) *exec.Cmd {
	t.Helper()
	for _, name := range []string{"ssh", "sshd", "ssh-keygen", "bwrap"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Fatalf("localhost SSH fixture requires %s: %v", name, err)
		}
	}
	dir := t.TempDir()
	hostKey, clientKey := filepath.Join(dir, "host"), filepath.Join(dir, "client")
	for _, key := range []string{hostKey, clientKey} {
		if output, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
			t.Fatalf("generate private fixture SSH key: %v: %s", err, output)
		}
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	publicKey, err := os.ReadFile(hostKey + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(knownHosts, append([]byte("[localhost]:"+port+" "), publicKey...), 0o600); err != nil {
		t.Fatal(err)
	}
	var serverOutput syncedOutput
	sshd, err := exec.LookPath("sshd")
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// The user namespace maps the test UID only. A private root keeps the
	// scratch paths' ancestors owned by that UID, while exact bind paths
	// let commands outside SSH inspect and stop the same project.
	sandbox := []string{"--die-with-parent", "--tmpfs", "/", "--dev", "/dev",
		"--ro-bind", "/usr", "/usr", "--ro-bind", "/etc", "/etc", "--ro-bind", "/proc", "/proc",
		"--dir", "/run/sshd", "--dir", account.HomeDir}
	for _, path := range []string{"/bin", "/sbin", "/lib", "/lib64"} {
		sandbox = append(sandbox, "--ro-bind-try", path, path)
	}
	for _, path := range []string{harness.root, environmentValue(harness.env, "TMPDIR"), environmentValue(harness.env, "XDG_RUNTIME_DIR")} {
		sandbox = append(sandbox, "--bind", path, path)
	}
	if terminal {
		sandbox = append(sandbox, "--unshare-pid")
	}
	sandbox = append(sandbox, "--ro-bind", dir, dir, "--remount-ro", "/")
	server := exec.Command("bwrap", append(sandbox,
		"--", sshd, "-D", "-e", "-f", "/dev/null", "-h", hostKey, "-p", port,
		"-o", "ListenAddress=127.0.0.1", "-o", "AuthorizedKeysFile="+clientKey+".pub", "-o", "PidFile="+filepath.Join(harness.root, "sshd.pid"),
		"-o", "StrictModes=no", "-o", "UsePAM=no", "-o", "PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no",
		"-o", "DisableForwarding=yes")...)
	server.Stdout, server.Stderr = &serverOutput, &serverOutput
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	serverExit := make(chan error, 1)
	go func() {
		serverExit <- server.Wait()
		close(serverExit)
	}()
	t.Cleanup(func() {
		_ = server.Process.Kill()
		<-serverExit
		if terminal && t.Failed() {
			t.Logf("private SSH server:\n%s", serverOutput.String())
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(serverOutput.String(), "Server listening on 127.0.0.1 port "+port+".") {
		select {
		case err := <-serverExit:
			t.Fatalf("private SSH server exited: %v: %s", err, serverOutput.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("private SSH server did not listen: %s", serverOutput.String())
		}
		time.Sleep(25 * time.Millisecond)
	}

	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	remote := "cd " + quote(project) + " && exec env -i"
	for _, name := range []string{"HOME", "PATH", "TERM", "TMPDIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR", "XDG_STATE_HOME",
		"TEAMUP_ENABLE_TEST_COMMANDS", "TEAMUP_TEST_EFFECT_DRAIN", "TEAMUP_TEST_IDLE_TIMEOUT", "TEAMUP_TEST_SHUTDOWN_BUDGET"} {
		remote += " " + quote(name+"="+environmentValue(harness.env, name))
	}
	if terminal {
		remote += ` SSH_CONNECTION="$SSH_CONNECTION"`
	}
	remote += " " + quote(harness.manager)
	for _, argument := range arguments {
		remote += " " + quote(argument)
	}
	// The private non-root daemon cannot write system login records for
	// a native SSH PTY. Allocate the menu's PTY inside the SSH session.
	if terminal {
		remote = "exec script -qefc " + quote("stty rows 36 cols 120 && "+remote) + " /dev/null"
	}
	command := exec.Command("ssh", "-4", "-T", "-F", "/dev/null", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
		"-o", "IdentityAgent=none", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile="+knownHosts,
		"-o", "GlobalKnownHostsFile=/dev/null", "-o", "ConnectTimeout=5", "-i", clientKey, "-p", port, "localhost", remote)
	command.Env = harness.env
	return command
}
