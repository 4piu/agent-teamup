//go:build acceptance

// Model-free native wire peers for SCALEHOST A-3/A-11. They implement only
// capability/list reads; every other native operation fails visibly.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"github.com/gorilla/websocket"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func record(kind, method string) {
	self, _ := os.Executable()
	p := filepath.Join(filepath.Dir(self), "native-reads.jsonl")
	f, e := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		panic(e)
	}
	defer f.Close()
	json.NewEncoder(f).Encode(map[string]any{"at": time.Now().UTC(), "pid": os.Getpid(), "app": kind, "method": method})
}
func main() {
	app := filepath.Base(os.Args[0])
	record(app, "launch")
	if app == "fail-codex" {
		fmt.Fprintln(os.Stderr, "SCALEHOST deliberate capability failure")
		os.Exit(1)
	}
	if app == "copilot" {
		s := bufio.NewScanner(os.Stdin)
		enc := json.NewEncoder(os.Stdout)
		for s.Scan() {
			var q map[string]json.RawMessage
			if json.Unmarshal(s.Bytes(), &q) != nil {
				continue
			}
			var m string
			json.Unmarshal(q["method"], &m)
			if q["id"] == nil {
				continue
			}
			record(app, m)
			var result any
			switch m {
			case "initialize":
				result = map[string]any{"protocolVersion": 1, "agentInfo": map[string]string{"name": "SCALEHOST fixture", "version": "1"}, "agentCapabilities": map[string]any{"loadSession": true, "sessionCapabilities": map[string]any{"list": map[string]any{}}}}
			case "session/list":
				result = map[string]any{"sessions": []any{}}
			default:
				enc.Encode(map[string]any{"jsonrpc": "2.0", "id": q["id"], "error": map[string]any{"code": -32601, "message": "unsupported fixture operation"}})
				continue
			}
			enc.Encode(map[string]any{"jsonrpc": "2.0", "id": q["id"], "result": result})
		}
		return
	}
	if app == "opencode" {
		cwd, _ := os.Getwd()
		l, e := net.Listen("tcp4", "127.0.0.1:0")
		if e != nil {
			panic(e)
		}
		json.NewEncoder(os.Stdout).Encode(map[string]any{"url": "http://" + l.Addr().String()})
		go func() { io.Copy(io.Discard, os.Stdin); l.Close() }()
		http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			record(app, r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			var result any
			switch r.URL.Path {
			case "/api/model":
				result = map[string]any{"location": map[string]string{"directory": cwd}, "data": []any{map[string]any{"id": "model", "providerID": "fixture", "name": "Fixture model", "enabled": true}}}
			case "/api/session":
				result = map[string]any{"data": []any{}}
			default:
				w.WriteHeader(404)
				result = map[string]any{"error": "unsupported fixture operation"}
			}
			json.NewEncoder(w).Encode(result)
		}))
		return
	}
	if app == "codex" {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		go func() { <-signals; os.Exit(0) }()
	}
	if app != "codex" {
		panic("unknown fixture executable name")
	}
	var socket string
	for i, a := range os.Args {
		if a == "--listen" && i+1 < len(os.Args) {
			socket = strings.TrimPrefix(os.Args[i+1], "unix://")
		}
	}
	l, e := net.Listen("unix", socket)
	if e != nil {
		panic(e)
	}
	defer l.Close()
	os.Chmod(socket, 0600)
	upgrade := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, e := upgrade.Upgrade(w, r, nil)
		if e != nil {
			return
		}
		defer c.Close()
		for {
			var q map[string]json.RawMessage
			if c.ReadJSON(&q) != nil {
				l.Close()
				return
			}
			if q["id"] == nil {
				continue
			}
			var m string
			json.Unmarshal(q["method"], &m)
			record(app, m)
			var result any
			switch m {
			case "initialize":
				result = map[string]any{"userAgent": "codex-cli/0.134.0", "platformFamily": "unix", "platformOs": "linux", "codexHome": os.Getenv("HOME")}
			case "model/list":
				result = map[string]any{"data": []any{map[string]any{"id": "fixture", "model": "fixture-model", "displayName": "Fixture model", "defaultReasoningEffort": "medium", "supportedReasoningEfforts": []any{map[string]string{"reasoningEffort": "medium", "description": "Fixture"}}}}}
			case "thread/list":
				result = map[string]any{"data": []any{}}
			default:
				c.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": q["id"], "error": map[string]any{"code": -32601, "message": "unsupported fixture operation"}})
				continue
			}
			if c.WriteJSON(map[string]any{"id": q["id"], "result": result}) != nil {
				return
			}
		}
	}))
}
