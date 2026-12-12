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
	"path/filepath"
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
	if !strings.Contains(started, fmt.Sprintf("\nListening on 0.0.0.0:%d, every network.\n", port)) {
		t.Errorf("web start does not say what it listens on:\n%s", started)
	}
	if got := addressLines(started); !sameList(got, want) {
		t.Errorf("web start addresses = %v, want %v", got, want)
	}

	status := string(menuCommand(t, r.run, "web", "status"))
	if !strings.HasPrefix(status, "Web page server: running\nListening on 0.0.0.0:"+fmt.Sprint(port)+", every network.\n") {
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
	if got := addressLines(started); !sameList(got, []string{only}) || strings.Contains(started, "every network") {
		t.Errorf("a page on 127.0.0.1 must print its one address and no `every network`; got %v:\n%s", got, started)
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
	if !strings.Contains(started, fmt.Sprintf("Listening on 0.0.0.0:%d, every network.", next)) {
		t.Errorf("web start still shows the listener when a public address is set:\n%s", started)
	}
	if document := r.statusJSON(t); !sameList(document.Addresses, []string{public}) || document.Address != public {
		t.Errorf("web status --json with a public address = %+v, want only %s", document, public)
	}
}

func TestMenuAddressRowListsEveryAddress(t *testing.T) {
	r := newAddressRoom(t, "addr-menu")
	port := freeLocalPort(t)
	r.save(t, fmt.Sprintf(`{"listen_host":"0.0.0.0","port":%d}`, port))
	others, _ := otherMachineAddresses(t, port)
	if len(others) == 0 {
		t.Skip("this computer has no non-loopback interface address to list")
	}
	all := append([]string{fmt.Sprintf("http://127.0.0.1:%d/", port)}, others...)
	menuCommand(t, r.run, "web", "start")

	r.h.env = replaceEnvironment(r.h.env, "TERM=xterm-256color", "DISPLAY=", "WAYLAND_DISPLAY=", "SSH_CONNECTION=", "NO_COLOR=")
	menu := newMenuTerminal(t, r.h.root, 200, 36)
	menu.open(r.project, r.h.env, r.h.manager)
	menu.wait("[Room]", "Web page server", "Address", all[0])
	// The row joins the addresses; the help panel lists them all after the listener.
	menu.waitForScreen(15*time.Second, "the Address row joins every address", func(screen string) bool {
		for _, line := range strings.Split(screen, "\n") {
			if strings.Contains(line, "Address") && strings.Contains(line, strings.Join(all, "  ·  ")) {
				return true
			}
		}
		return false
	})
	menu.selectRow("Address", "")
	menu.waitHelp(fmt.Sprintf("Listening on 0.0.0.0:%d. %s", port, strings.Join(all, " ")))
	menu.quit()
}
