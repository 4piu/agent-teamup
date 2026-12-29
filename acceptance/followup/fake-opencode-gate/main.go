//go:build acceptance

// fake-opencode-gate stands in for `opencode` as the host's opencode_binary in
// the HOSTFIX cases. Anything but `serve --stdio` runs the real OpenCode named
// in `real-opencode` beside this executable, unchanged. `serve --stdio` runs
// the real server behind a loopback HTTP relay and reports the relay's URL in
// the startup record, so the host talks to the relay. The relay forwards every
// request unchanged and records `POST /api/session/<id>/model` bodies, the
// session reads and their order in `gate-record.jsonl` beside this executable.
// Two files beside this executable switch a withholding, read on every request
// so a case turns them on and off while the app runs:
//   - `hold-get`: a session read (GET /api/session/<id>) is held until the file
//     is removed (the read-back never answers);
//   - `hold-get-once`: the first session read is held until the host gives up
//     on it, then the file is removed (a read-back that never confirms, once).
//
// On SIGTERM or SIGINT, or when its stdin closes, it stops the real server.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var sessionPath = regexp.MustCompile(`^/api/session/[^/]+$`)
var createdRE = regexp.MustCompile(`"created":(\d+)`)
var commandPath = regexp.MustCompile(`^/api/session/[^/]+/command$`)
var modelPath = regexp.MustCompile(`^/api/session/[^/]+/model$`)

func main() {
	self, _ := os.Executable()
	dir := filepath.Dir(self)
	raw, err := os.ReadFile(filepath.Join(dir, "real-opencode"))
	if err != nil {
		os.Exit(97)
	}
	real := strings.TrimSpace(string(raw))
	if len(os.Args) < 3 || os.Args[1] != "serve" || os.Args[2] != "--stdio" {
		_ = syscall.Exec(real, append([]string{real}, os.Args[1:]...), os.Environ())
		os.Exit(98)
	}
	cmd := exec.Command(real, os.Args[1:]...)
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	childIn, _ := cmd.StdinPipe()
	childOut, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		os.Exit(99)
	}
	kill := func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() { <-stop; kill(); os.Exit(0) }()
	go func() { _, _ = io.Copy(childIn, os.Stdin); _ = childIn.Close() }()
	go func() { _ = cmd.Wait(); os.Exit(0) }()

	out := bufio.NewReader(childOut)
	line, err := out.ReadBytes('\n')
	if err != nil {
		kill()
		os.Exit(95)
	}
	var startup struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(line, &startup) != nil {
		kill()
		os.Exit(94)
	}
	target, err := url.Parse(startup.URL)
	if err != nil {
		kill()
		os.Exit(93)
	}
	g := &gate{dir: dir, proxy: httputil.NewSingleHostReverseProxy(target)}
	// AUTORESUME2: the event stream's execution frames are recorded as they pass, so a
	// case reads the error type OpenCode reported and the frame's own time.
	g.proxy.ModifyResponse = func(r *http.Response) error {
		if strings.HasPrefix(r.Header.Get("Content-Type"), "text/event-stream") {
			r.Body = &sseTap{ReadCloser: r.Body, g: g}
		}
		return nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		kill()
		os.Exit(92)
	}
	go func() { _ = http.Serve(ln, g) }()
	front, _ := json.Marshal(map[string]string{"url": "http://" + ln.Addr().String()})
	_, _ = os.Stdout.Write(append(front, '\n'))
	_, _ = io.Copy(os.Stdout, out)
	select {}
}

type gate struct {
	dir   string
	proxy *httputil.ReverseProxy
	mu    sync.Mutex
}

func (g *gate) flag(name string) bool {
	_, err := os.Stat(filepath.Join(g.dir, name))
	return err == nil
}

// flagTime is when the flag file was made, in Unix milliseconds (0 when absent).
func (g *gate) flagTime(name string) int64 {
	info, err := os.Stat(filepath.Join(g.dir, name))
	if err != nil {
		return 0
	}
	return info.ModTime().UnixMilli()
}

func (g *gate) record(kind string, fields map[string]any) {
	fields["event"] = kind
	fields["at"] = time.Now().UTC().Format(time.RFC3339Nano)
	line, _ := json.Marshal(fields)
	g.mu.Lock()
	defer g.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(g.dir, "gate-record.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		// Every write the host makes, kept with its path and the start of its body.
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if len(body) > 600 {
			body = body[:600]
		}
		g.record("request", map[string]any{"method": r.Method, "path": r.URL.Path, "body": string(body)})
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/experimental/usage/limits":
		// the model-free usage read is answered from usage-limits.json
		// beside this executable, or fails (usage-limits-fail); each read is recorded.
		g.record("usage_read", map[string]any{"query": r.URL.RawQuery})
		if g.flag("usage-limits-fail") {
			http.Error(w, "fixture: the usage read failed", http.StatusInternalServerError)
			return
		}
		if body, err := os.ReadFile(filepath.Join(g.dir, "usage-limits.json")); err == nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
			return
		}
	case r.Method == http.MethodPost && modelPath.MatchString(r.URL.Path):
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		g.record("switch_model", map[string]any{"body": json.RawMessage(body)})
	case r.Method == http.MethodPost && commandPath.MatchString(r.URL.Path):
		// A typed command: recorded with its path and body; with intercept-command
		// beside this executable it is answered 204 and the real server never runs it.
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		g.record("typed_command", map[string]any{"path": r.URL.Path, "body": json.RawMessage(body)})
		if g.flag("intercept-command") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	case r.Method == http.MethodGet && sessionPath.MatchString(r.URL.Path):
		g.record("session_read", map[string]any{})
		if g.flag("hold-get-once") {
			_ = os.Remove(filepath.Join(g.dir, "hold-get-once"))
			g.record("withheld_session_read", map[string]any{})
			<-r.Context().Done()
			return
		}
		if g.flag("hold-get") {
			g.record("withheld_session_read", map[string]any{})
			for g.flag("hold-get") {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
	}
	g.proxy.ServeHTTP(w, r)
}

// sseTap passes an event stream through and records its execution frames.
type sseTap struct {
	io.ReadCloser
	g   *gate
	buf []byte
}

func (s *sseTap) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	s.buf = append(s.buf, p[:n]...)
	for {
		i := bytes.IndexByte(s.buf, '\n')
		if i < 0 {
			break
		}
		line := string(s.buf[:i])
		s.buf = s.buf[i+1:]
		if rest, ok := strings.CutPrefix(line, "data:"); ok && (strings.Contains(rest, "session.execution.") || strings.Contains(rest, "session.step.failed")) {
			s.g.record("sse_frame", map[string]any{"frame": strings.TrimSpace(rest)})
			// While hold-succeeded exists beside this executable, a turn's end is withheld
			// from the host, so the turn reads as still running.
			// Only a frame created after the file did is withheld, so a replayed earlier one passes.
			if m := createdRE.FindStringSubmatch(rest); m != nil && strings.Contains(rest, "session.execution.succeeded") {
				created, _ := strconv.ParseInt(m[1], 10, 64)
				for s.g.flag("hold-succeeded") && s.g.flagTime("hold-succeeded") <= created {
					time.Sleep(50 * time.Millisecond)
				}
			}
		}
	}
	return n, err
}
