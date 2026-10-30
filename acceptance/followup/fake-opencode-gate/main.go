//go:build acceptance

// fake-opencode-gate stands in for `opencode` as the host's opencode_binary in
// P6-3 case O-17. Without the file `gate-on` beside this executable it execs
// the real OpenCode named in `real-opencode`, unchanged. With it, it starts the
// real `opencode serve` and puts a transparent reverse proxy in front: the
// printed startup URL is the proxy's. The proxy forwards every request
// untouched except `GET /api/mcp`, which it answers 200 with `data: []`
// throughout, so Teamup's tools never look connected. It records each launch
// in `gate-record.jsonl` beside this executable.
package main

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	self, _ := os.Executable()
	dir := filepath.Dir(self)
	raw, err := os.ReadFile(filepath.Join(dir, "real-opencode"))
	if err != nil {
		os.Exit(97)
	}
	real := strings.TrimSpace(string(raw))
	if _, err := os.Stat(filepath.Join(dir, "gate-on")); err != nil {
		_ = syscall.Exec(real, append([]string{real}, os.Args[1:]...), os.Environ())
		os.Exit(98)
	}
	cmd := exec.Command(real, os.Args[1:]...)
	cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
	cmd.Env = os.Environ()
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		os.Exit(99)
	}
	record(dir, "launch", map[string]any{"args": os.Args[1:]})
	reader := bufio.NewReader(out)
	line, err := reader.ReadString('\n')
	if err != nil {
		os.Exit(96)
	}
	var started struct {
		URL string `json:"url"`
	}
	if json.Unmarshal([]byte(line), &started) != nil || started.URL == "" {
		os.Exit(95)
	}
	target, _ := url.Parse(started.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/mcp" {
			record(dir, "mcp_answered_empty", map[string]any{})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"location":{"directory":"."},"data":[]}`))
			return
		}
		proxy.ServeHTTP(w, r)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(94)
	}
	go func() { _ = http.Serve(ln, handler) }()
	enc, _ := json.Marshal(map[string]string{"url": "http://" + ln.Addr().String()})
	os.Stdout.Write(append(enc, '\n'))
	go func() {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
		<-stop
		_ = cmd.Process.Kill()
		os.Exit(0)
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				os.Stdout.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	_ = cmd.Wait()
	time.Sleep(50 * time.Millisecond)
}

func record(dir, event string, fields map[string]any) {
	fields["event"] = event
	fields["at"] = time.Now().UTC().Format(time.RFC3339Nano)
	line, _ := json.Marshal(fields)
	f, err := os.OpenFile(filepath.Join(dir, "gate-record.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}
