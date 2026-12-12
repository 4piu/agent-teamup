//go:build linux && acceptance

package conformance

// The web page's addresses on a real room with the real Web UI bundle: a page
// on every network lists this computer's own address and one per network
// interface that is up, skipping container and VM bridges; a page on one host
// lists that host; a public address replaces the list. No live room.

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// bridgePrefixes are the interface names whose addresses are never listed.
var bridgePrefixes = []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "vEthernet"}

// otherMachineAddresses is what the rule lists after the loopback entry on
// this computer: IPv4 addresses of interfaces that are up and not loopback,
// in the system's interface order, without bridge interfaces. skipped holds
// the addresses of bridge interfaces, which must never appear.
func otherMachineAddresses(t *testing.T, port int) (listed, skipped []string) {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		bridge := false
		for _, prefix := range bridgePrefixes {
			bridge = bridge || strings.HasPrefix(iface.Name, prefix)
		}
		addresses, err := iface.Addrs()
		if err != nil {
			t.Fatal(err)
		}
		for _, address := range addresses {
			network, ok := address.(*net.IPNet)
			if !ok || network.IP.To4() == nil {
				continue
			}
			text := fmt.Sprintf("http://%s:%d/", network.IP, port)
			if bridge {
				skipped = append(skipped, text)
			} else {
				listed = append(listed, text)
			}
		}
	}
	return listed, skipped
}

type addressRoom struct {
	h       *conformanceHarness
	project string
	run     func(...string) ([]byte, error)
	file    string
}

func newAddressRoom(t *testing.T, name string) *addressRoom {
	t.Helper()
	h := newConformanceHarness(t)
	web := buildTerminalMenuBundle(t, h.root, "webui", []string{"plugin.schema.json"})
	project := h.project(t, name)
	run := webProjectCommand(h, project, 30*time.Second)
	t.Cleanup(func() { _, _ = run("web", "stop") })
	h.installBundle(t, project, web)
	menuCommand(t, run, "config", "set", "on_demand", "true")
	return &addressRoom{h: h, project: project, run: run, file: filepath.Join(project, ".teamup", "config", "plugin.webui.json")}
}

func (r *addressRoom) save(t *testing.T, settings string) {
	t.Helper()
	if err := os.WriteFile(r.file, []byte(settings+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// addressLines are the `Address:` values of a start or status output, in order.
func addressLines(output string) []string {
	var lines []string
	for _, line := range strings.Split(output, "\n") {
		if value, ok := strings.CutPrefix(line, "Address: "); ok {
			lines = append(lines, value)
		}
	}
	return lines
}

type webStatusDocument struct {
	State     string   `json:"state"`
	Address   string   `json:"address"`
	Addresses []string `json:"addresses"`
	Listen    string   `json:"listen"`
}

func (r *addressRoom) statusJSON(t *testing.T) webStatusDocument {
	t.Helper()
	out, err := r.run("web", "status", "--json")
	if err != nil {
		t.Fatalf("web status --json: %v\n%s", err, out)
	}
	var status webStatusDocument
	if err := json.Unmarshal(out, &status); err != nil {
		t.Fatalf("web status --json: %v\n%s", err, out)
	}
	return status
}

func sameList(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestWildcardPageListsThisComputersAddresses(t *testing.T) {
	r := newAddressRoom(t, "addr-wild")
	port := freeLocalPort(t)
	r.save(t, fmt.Sprintf(`{"listen_host":"0.0.0.0","port":%d}`, port))
	others, bridges := otherMachineAddresses(t, port)
	if len(others) == 0 {
		t.Skip("this computer has no non-loopback interface address to list")
	}
	want := append([]string{fmt.Sprintf("http://127.0.0.1:%d/", port)}, others...)

	started := string(menuCommand(t, r.run, "web", "start"))
	if !strings.Contains(started, fmt.Sprintf("\nListening on 0.0.0.0:%d\n", port)) {
		t.Errorf("web start does not say what it listens on:\n%s", started)
	}
	if strings.Contains(started, "every network") {
		t.Errorf("the listener line carries no suffix:\n%s", started)
	}
	if got := addressLines(started); !sameList(got, want) {
		t.Errorf("web start addresses = %v, want %v", got, want)
	}

	status := string(menuCommand(t, r.run, "web", "status"))
	if !strings.HasPrefix(status, "Web page server: running\nListening on 0.0.0.0:"+fmt.Sprint(port)+"\n") {
		t.Errorf("web status does not lead with the listener:\n%s", status)
	}
	if got := addressLines(status); !sameList(got, want) {
		t.Errorf("web status addresses = %v, want %v", got, want)
	}

	document := r.statusJSON(t)
	if !sameList(document.Addresses, want) || document.Address != want[0] || !strings.HasSuffix(document.Listen, fmt.Sprintf(":%d", port)) {
		t.Errorf("web status --json = %+v, want address %s and addresses %v", document, want[0], want)
	}
	for _, skipped := range bridges {
		for _, listed := range document.Addresses {
			if listed == skipped {
				t.Errorf("a bridge interface's address %s is listed", skipped)
			}
		}
	}

	// A page fetch through each listed address answers.
	client := &http.Client{Timeout: 10 * time.Second}
	for _, address := range document.Addresses {
		response, err := client.Get(address)
		if err != nil {
			t.Errorf("GET %s: %v", address, err)
			continue
		}
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Errorf("GET %s answered %d, want 200", address, response.StatusCode)
		}
	}

	// The room line names the other machines' addresses.
	menuCommand(t, r.run, "web", "stop")
	menuCommand(t, r.run, "stop")
	room := string(menuCommand(t, r.run, "start"))
	lines := strings.Split(strings.TrimRight(room, "\n"), "\n")
	if len(lines) < 2 {
		t.Fatalf("room start printed too little:\n%s", room)
	}
	if lines[len(lines)-2] != "Room running. Open it at "+want[0] || lines[len(lines)-1] != "From another machine: "+strings.Join(others, ", ") {
		t.Errorf("room line = %q, want it to end with %q and %q:\n%s", lines[len(lines)-2:], "Room running. Open it at "+want[0], "From another machine: "+strings.Join(others, ", "), room)
	}
}

func TestSpecificHostAndPublicAddressPages(t *testing.T) {
	r := newAddressRoom(t, "addr-one")
	port := freeLocalPort(t)
	r.save(t, fmt.Sprintf(`{"listen_host":"127.0.0.1","port":%d}`, port))
	started := string(menuCommand(t, r.run, "web", "start"))
	only := fmt.Sprintf("http://127.0.0.1:%d/", port)
	if got := addressLines(started); !sameList(got, []string{only}) || strings.Contains(started, ", every network") {
		t.Errorf("a page on 127.0.0.1 must print its one address and no the wildcard suffix; got %v:\n%s", got, started)
	}
	if document := r.statusJSON(t); !sameList(document.Addresses, []string{only}) || document.Address != only {
		t.Errorf("web status --json for a page on 127.0.0.1 = %+v, want only %s", document, only)
	}
	menuCommand(t, r.run, "web", "stop")

	// A public address replaces the list, on a page that listens on every network.
	next := freeLocalPort(t)
	public := "https://teamup.example.test/room/"
	r.save(t, fmt.Sprintf(`{"listen_host":"0.0.0.0","port":%d,"public_url":%q}`, next, public))
	started = string(menuCommand(t, r.run, "web", "start"))
	if got := addressLines(started); !sameList(got, []string{public}) {
		t.Errorf("a public address must replace the list; web start printed %v:\n%s", got, started)
	}
	if !strings.Contains(started, fmt.Sprintf("\nListening on 0.0.0.0:%d\n", next)) {
		t.Errorf("web start still shows the listener when a public address is set:\n%s", started)
	}
	if document := r.statusJSON(t); !sameList(document.Addresses, []string{public}) || document.Address != public {
		t.Errorf("web status --json with a public address = %+v, want only %s", document, public)
	}
}

// menuWithBrowserOpener opens the terminal menu for the room with a display
// and a stub browser opener that records the address it is given.
func (r *addressRoom) menuWithBrowserOpener(t *testing.T, columns, rows int) (*menuTerminal, string) {
	t.Helper()
	bin := filepath.Join(r.h.root, "opener")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(r.h.root, "opened-address")
	opener := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> '" + log + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte(opener), 0o700); err != nil {
		t.Fatal(err)
	}
	r.h.env = replaceEnvironment(r.h.env, "TERM=xterm-256color", "DISPLAY=:99", "WAYLAND_DISPLAY=", "SSH_CONNECTION=", "NO_COLOR=", "PATH="+bin+":"+os.Getenv("PATH"))
	menu := newMenuTerminal(t, r.h.root, columns, rows)
	menu.open(r.project, r.h.env, r.h.manager)
	return menu, log
}

// lineWith returns the index of the first screen line holding every word.
func lineWith(lines []string, words ...string) int {
	for i, line := range lines {
		ok := true
		for _, word := range words {
			ok = ok && strings.Contains(line, word)
		}
		if ok {
			return i
		}
	}
	return -1
}

func TestMenuShowsTheListenerAndEveryAddress(t *testing.T) {
	r := newAddressRoom(t, "addr-menu")
	port := freeLocalPort(t)
	r.save(t, fmt.Sprintf(`{"listen_host":"0.0.0.0","port":%d}`, port))
	others, _ := otherMachineAddresses(t, port)
	if len(others) == 0 {
		t.Skip("this computer has no non-loopback interface address to list")
	}
	all := append([]string{fmt.Sprintf("http://127.0.0.1:%d/", port)}, others...)
	listener := fmt.Sprintf("0.0.0.0:%d", port)
	menuCommand(t, r.run, "web", "start")

	menu, openedLog := r.menuWithBrowserOpener(t, 110, 36)
	menu.wait("[Room]", "Web page server", "Listening on", "Address", "Pairing code", "Open in browser")
	menu.waitForScreen(15*time.Second, "the room's state in the top bar", func(screen string) bool {
		return strings.Contains(strings.SplitN(screen, "\n", 2)[0], "Running")
	})
	screen := menu.screen()
	lines := strings.Split(screen, "\n")
	// The top bar shows the listener while the page runs.
	if bar := lineWith(lines, "Teamup", "Running", listener); bar != 0 {
		t.Errorf("the top bar must show the listener %s on its first line:\n%s", listener, screen)
	}
	// A read-only row with the bare listener.
	if row := lineWith(lines, "Listening on", listener); row < 0 || strings.Contains(lines[row], "every network") {
		t.Errorf("the Listening on row must read the bare %s:\n%s", listener, screen)
	}
	// One Address line per address, the first on the row and the rest below it, in order.
	first := lineWith(lines, "Address", all[0])
	if first < 0 {
		t.Fatalf("no Address row with %s:\n%s", all[0], screen)
	}
	for i, address := range all[1:] {
		if lines[first+1+i] == "" || !strings.Contains(lines[first+1+i], address) || strings.Contains(lines[first+1+i], "Pairing code") {
			t.Errorf("line %d under the Address row must hold %s:\n%s", i+1, address, screen)
		}
	}
	// The whole block is one selectable row; with several addresses the help says where each works.
	menu.selectRow("Address", all[0])
	menu.waitHelp("Open the page at one of these addresses. The first works on this computer, the others from another machine.")
	// Open in browser opens the first address.
	menu.selectRow("Open in browser", "")
	menu.keys("Enter")
	menu.wait("Opened in your browser.")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		data, _ := os.ReadFile(openedLog)
		if strings.TrimSpace(string(data)) == all[0] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Open in browser must open the first address %s; the opener got %q", all[0], data)
		}
	}
	menu.quit()
}

func TestMenuShowsOneAddressForAPageOnOneHost(t *testing.T) {
	r := newAddressRoom(t, "addr-menu-one")
	port := freeLocalPort(t)
	r.save(t, fmt.Sprintf(`{"listen_host":"127.0.0.1","port":%d}`, port))
	menuCommand(t, r.run, "web", "start")
	address := fmt.Sprintf("http://127.0.0.1:%d/", port)
	listener := fmt.Sprintf("127.0.0.1:%d", port)
	menu, _ := r.menuWithBrowserOpener(t, 110, 36)
	menu.wait("[Room]", "Listening on", listener, "Address", address)
	menu.waitForScreen(15*time.Second, "the room's state in the top bar", func(screen string) bool {
		return strings.Contains(strings.SplitN(screen, "\n", 2)[0], "Running")
	})
	screen := menu.screen()
	lines := strings.Split(screen, "\n")
	if bar := lineWith(lines, "Teamup", "Running", listener); bar != 0 {
		t.Errorf("the top bar must show the listener %s:\n%s", listener, screen)
	}
	row := lineWith(lines, "Address", address)
	if row < 0 || strings.Contains(lines[row+1], "http://") {
		t.Errorf("a page on one host shows exactly one Address line:\n%s", screen)
	}
	menu.selectRow("Address", address)
	menu.waitHelp("Open the page at this address.")
	menu.quit()
}

// An explicit IPv4 wildcard stays IPv4 in what is printed and what is bound.
func TestExplicitIPv4WildcardStaysIPv4(t *testing.T) {
	r := newAddressRoom(t, "addr-ipv4")
	port := freeLocalPort(t)
	started := string(menuCommand(t, r.run, "web", "start", "--listen", fmt.Sprintf("0.0.0.0:%d", port)))
	if !strings.Contains(started, fmt.Sprintf("\nListening on 0.0.0.0:%d\n", port)) {
		t.Errorf("web start --listen 0.0.0.0 must print the bare 0.0.0.0 listener:\n%s", started)
	}
	if document := r.statusJSON(t); document.Listen != fmt.Sprintf("0.0.0.0:%d", port) {
		t.Errorf("web status --json listen = %q, want 0.0.0.0:%d", document.Listen, port)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	if response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", port)); err != nil {
		t.Errorf("the IPv4 address must answer: %v", err)
	} else {
		response.Body.Close()
	}
	if response, err := client.Get(fmt.Sprintf("http://[::1]:%d/", port)); err == nil {
		response.Body.Close()
		t.Errorf("an IPv4 wildcard must not answer on ::1")
	}
}

// A foreground page on every network prints the other machines' addresses on
// one line just before its status line.
func TestForegroundWildcardPagePrintsOtherMachinesLine(t *testing.T) {
	r := newAddressRoom(t, "addr-foreground")
	port := freeLocalPort(t)
	others, _ := otherMachineAddresses(t, port)
	if len(others) == 0 {
		t.Skip("this computer has no non-loopback interface address to list")
	}
	first := fmt.Sprintf("http://127.0.0.1:%d/", port)
	command := exec.Command(r.h.manager, "open", "--listen", fmt.Sprintf("0.0.0.0:%d", port))
	command.Dir, command.Env = r.project, r.h.env
	terminal := startWebTerminal(t, command)
	waitWebCondition(t, 15*time.Second, "foreground status line", func() bool {
		return webForegroundLine.MatchString(terminal.output.String())
	})
	output := terminal.output.String()
	listening := regexp.MustCompile(fmt.Sprintf(`Teamup Web UI is listening on (0\.0\.0\.0|\[::\]):%d\.`, port))
	if !listening.MatchString(output) {
		t.Errorf("the foreground page does not say it listens on every network at port %d: %q", port, output)
	}
	wantLines := []string{
		"Press Ctrl-C to stop.",
		"From another machine: " + strings.Join(others, ", "),
		"Teamup Web UI: " + first + " · pairing code ",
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
	if _, err := terminal.master.Write([]byte{3}); err != nil {
		t.Fatal(err)
	}
	terminal.finish(t)
}

// The room line follows the page server that is running, not the saved file.
func TestRoomLineFollowsTheRunningPageServer(t *testing.T) {
	r := newAddressRoom(t, "addr-precedence")
	saved, running := freeLocalPort(t), freeLocalPort(t)
	for running == saved {
		running = freeLocalPort(t)
	}
	r.save(t, fmt.Sprintf(`{"listen_host":"127.0.0.1","port":%d}`, saved))
	others, _ := otherMachineAddresses(t, running)
	if len(others) == 0 {
		t.Skip("this computer has no non-loopback interface address to list")
	}
	menuCommand(t, r.run, "start")
	menuCommand(t, r.run, "web", "start", "--listen", fmt.Sprintf("0.0.0.0:%d", running))
	menuCommand(t, r.run, "stop") // the room only; the page server keeps running
	room := string(menuCommand(t, r.run, "start"))
	lines := strings.Split(strings.TrimRight(room, "\n"), "\n")
	wantOpen := fmt.Sprintf("Room running. Open it at http://127.0.0.1:%d/", running)
	wantOthers := "From another machine: " + strings.Join(others, ", ")
	if len(lines) < 2 || lines[len(lines)-2] != wantOpen || lines[len(lines)-1] != wantOthers {
		t.Errorf("the room line must follow the running page server (port %d), not the saved file (port %d); want %q and %q:\n%s", running, saved, wantOpen, wantOthers, room)
	}
}
