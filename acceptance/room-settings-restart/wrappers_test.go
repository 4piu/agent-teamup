//go:build acceptance

package roomsettings

import (
	"bufio"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

//go:embed native_hosts/*.mjs
var nativeHostSources embed.FS

type hostFrame struct {
	Kind, ID, Text, Error string
	Input                 map[string]any
}
type wrapperHost struct {
	t       *testing.T
	stdin   io.WriteCloser
	frames  chan hostFrame
	exits   chan error
	cmd     *exec.Cmd
	serial  int
	pending []map[string]any
	closed  bool
}

func (r *room) startWrapper(route, subject string) *wrapperHost {
	r.t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		r.t.Fatal("controlled native host requires node; do not silently skip")
	}
	manager := requiredBuild(r.t, "ROOM_SETTINGS_MANAGER_BINARY")
	bin := filepath.Join(r.root, "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Symlink(manager, filepath.Join(bin, "teamup")); err != nil {
		r.t.Fatal(err)
	}
	r.must("connector", route, "install")
	writeFixture(r.t, filepath.Join(r.path, "package.json"), []byte(`{"type":"module"}`), 0600)
	driver, err := nativeHostSources.ReadFile("native_hosts/driver.mjs")
	if err != nil {
		r.t.Fatal(err)
	}
	driverPath := filepath.Join(r.root, "native-driver.mjs")
	writeFixture(r.t, driverPath, driver, 0600)
	if route == "copilot" {
		sdk, err := nativeHostSources.ReadFile("native_hosts/copilot-sdk.mjs")
		if err != nil {
			r.t.Fatal(err)
		}
		module := filepath.Join(r.path, "node_modules", "@github", "copilot-sdk")
		writeFixture(r.t, filepath.Join(module, "package.json"), []byte(`{"type":"module","exports":{"./extension":"./extension.mjs"}}`), 0600)
		writeFixture(r.t, filepath.Join(module, "extension.mjs"), sdk, 0600)
	}
	cmd := exec.Command(node, driverPath)
	cmd.Dir = r.path
	cmd.Env = append(append([]string{}, r.env...), "ROOM_SETTINGS_PROJECT="+r.path, "ROOM_SETTINGS_ROUTE="+route, "ROOM_SETTINGS_SUBJECT="+subject, "PATH="+bin+":"+os.Getenv("PATH"))
	h := &wrapperHost{t: r.t, cmd: cmd, frames: make(chan hostFrame, 128), exits: make(chan error, 1)}
	h.stdin, err = cmd.StdinPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	stderr, err := os.Create(filepath.Join(r.root, route+"-native.stderr"))
	if err != nil {
		r.t.Fatal(err)
	}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 1024*1024)
		for scanner.Scan() {
			var frame hostFrame
			if err := json.Unmarshal(scanner.Bytes(), &frame); err != nil {
				h.frames <- hostFrame{Error: fmt.Sprintf("invalid host frame: %s", scanner.Text())}
				continue
			}
			h.frames <- frame
		}
		close(h.frames)
	}()
	go func() { h.exits <- cmd.Wait() }()
	r.t.Cleanup(func() { h.close(); _ = stderr.Close() })
	if frame := h.next(); frame.Kind != "ready" {
		r.t.Fatalf("native host was not ready: %+v", frame)
	}
	return h
}
func (h *wrapperHost) next() hostFrame {
	h.t.Helper()
	select {
	case frame, ok := <-h.frames:
		if !ok {
			h.t.Fatal("controlled host closed stdout")
		}
		if frame.Error != "" {
			h.t.Fatal(frame.Error)
		}
		return frame
	case <-time.After(20 * time.Second):
		h.t.Fatal("controlled host response timeout")
	}
	return hostFrame{}
}
func (h *wrapperHost) request(method string, args map[string]any) string {
	h.t.Helper()
	h.serial++
	id := fmt.Sprint(h.serial)
	data, err := json.Marshal(map[string]any{"id": id, "method": method, "args": args})
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := fmt.Fprintln(h.stdin, string(data)); err != nil {
		h.t.Fatal(err)
	}
	for {
		frame := h.next()
		if frame.Kind == "native" {
			h.pending = append(h.pending, frame.Input)
			continue
		}
		if frame.Kind != "reply" || frame.ID != id {
			h.t.Fatalf("unexpected control response: %+v", frame)
		}
		return frame.Text
	}
}
func (h *wrapperHost) native() map[string]any {
	h.t.Helper()
	if len(h.pending) > 0 {
		input := h.pending[0]
		h.pending = h.pending[1:]
		h.t.Logf("controlled native input: %+v", input)
		return input
	}
	frame := h.next()
	if frame.Kind != "native" {
		h.t.Fatalf("wanted native call: %+v", frame)
	}
	h.t.Logf("controlled native input: %+v", frame.Input)
	return frame.Input
}
func (h *wrapperHost) close() {
	if h.closed {
		return
	}
	h.closed = true
	_ = h.stdin.Close()
	select {
	case err := <-h.exits:
		if err != nil {
			h.t.Errorf("native host exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		_ = h.cmd.Process.Kill()
		<-h.exits
		h.t.Error("native host failed to close after stdin EOF")
	}
}

func (h *wrapperHost) quiet() {
	h.t.Helper()
	if len(h.pending) != 0 {
		h.t.Fatalf("unexpected queued native calls: %+v", h.pending)
	}
	select {
	case frame, ok := <-h.frames:
		if !ok {
			h.t.Fatal("native host exited during quiet observation")
		}
		h.t.Fatalf("unexpected host activity after the delivered batch: %+v", frame)
	case <-time.After(2 * time.Second):
	}
}
func (r *room) onlyAgent() string {
	var page struct{ Members []struct{ ID, Kind string } }
	decode(r.t, r.must("members", "--json"), &page)
	var ids []string
	for _, member := range page.Members {
		if member.Kind == "agent" {
			ids = append(ids, member.ID)
		}
	}
	if len(ids) != 1 {
		r.t.Fatalf("wanted one controlled agent, got %v", ids)
	}
	return ids[0]
}
