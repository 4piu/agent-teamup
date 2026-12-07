//go:build acceptance

// Model-free native wire peers for managed worker launch tests. Records the actual
// adapter's argv/config; never invokes an installed native application.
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

const subject = "123e4567-e89b-42d3-a456-426614174000"
const ocSubject = "ses_managedroot12345678901234"

func cwd() string {
	s, e := os.Getwd()
	if e != nil {
		panic(e)
	}
	return s
}
func record(kind string, value any) {
	self, _ := os.Executable()
	f, e := os.OpenFile(filepath.Join(filepath.Dir(self), "observations.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		panic(e)
	}
	defer f.Close()
	if e = json.NewEncoder(f).Encode(map[string]any{"app": filepath.Base(self), "kind": kind, "at": time.Now().UTC(), "pid": os.Getpid(), "value": value}); e != nil {
		panic(e)
	}
}
func thread() map[string]any {
	return map[string]any{"id": subject, "sessionId": subject, "cwd": cwd(), "source": "cli", "status": map[string]string{"type": "idle"}}
}
func main() {
	stopped := make(chan os.Signal, 1)
	signal.Notify(stopped, syscall.SIGTERM)
	go func() { <-stopped; os.Exit(0) }()
	app := filepath.Base(os.Args[0])
	record("launch", map[string]any{"args": os.Args[1:], "cwd": cwd(), "config": os.Getenv("OPENCODE_CONFIG_CONTENT")})
	if app == "opencode" {
		serveOpenCode()
		return
	}
	if app != "codex" && app != "copilot" {
		panic("unexpected peer name")
	}
	if app == "codex" {
		endpoint := ""
		for i, arg := range os.Args {
			if arg == "--listen" && i+1 < len(os.Args) {
				endpoint = os.Args[i+1]
			}
		}
		if !strings.HasPrefix(endpoint, "unix://") {
			panic("missing Unix websocket endpoint")
		}
		socket := strings.TrimPrefix(endpoint, "unix://")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			panic(err)
		}
		if err = os.Chmod(socket, 0600); err != nil {
			panic(err)
		}
		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		_ = http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			serve(app, func() ([]byte, error) { _, b, e := conn.ReadMessage(); return b, e }, conn.WriteJSON)
			// The owned App Server lifetime ends with its sole controller.
			_ = conn.Close()
			_ = listener.Close()
			os.Exit(0)
		}))
		return
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 65536), 4<<20)
	out := json.NewEncoder(os.Stdout)
	serve(app, func() ([]byte, error) {
		if in.Scan() {
			return in.Bytes(), nil
		}
		return nil, io.EOF
	}, out.Encode)
}
func serve(app string, read func() ([]byte, error), write func(any) error) {
	for {
		message, err := read()
		if err != nil {
			return
		}
		var q struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if e := json.Unmarshal(message, &q); e != nil {
			panic(e)
		}
		if q.ID == nil {
			continue
		}
		record(q.Method, json.RawMessage(q.Params))
		var result any
		if app == "copilot" {
			switch q.Method {
			case "initialize":
				result = map[string]any{"protocolVersion": 1, "agentInfo": map[string]string{"name": "fixture", "version": "1"}, "agentCapabilities": map[string]any{"loadSession": true, "sessionCapabilities": map[string]any{"list": map[string]any{}}}}
			case "session/list":
				result = map[string]any{"sessions": []any{}}
			case "session/new":
				result = map[string]any{
					"sessionId": subject,
					"models": map[string]any{
						"availableModels": []any{map[string]any{"modelId": "auto", "name": "Auto"}},
						"currentModelId":  "auto",
					},
				}
			case "session/load":
				result = map[string]any{}
			case "session/prompt":
				result = map[string]string{"stopReason": "end_turn"}
			default:
				panic("unexpected ACP request: " + q.Method)
			}
		} else {
			switch q.Method {
			case "initialize":
				result = map[string]any{"userAgent": "codex-cli/0.153.4", "platformFamily": "unix", "platformOs": "linux", "codexHome": os.Getenv("HOME")}
			case "model/list":
				result = map[string]any{"data": []any{map[string]any{"id": "fixture", "model": "fixture-model", "displayName": "Fixture", "defaultReasoningEffort": "medium", "supportedReasoningEfforts": []any{map[string]string{"reasoningEffort": "medium", "description": "Fixture"}}}}}
			case "thread/list":
				result = map[string]any{"data": []any{}, "nextCursor": nil}
			case "thread/start", "thread/resume":
				var p struct {
					CWD, Model, Sandbox string
					Config              map[string]any
				}
				if e := json.Unmarshal(q.Params, &p); e != nil {
					panic(e)
				}
				effort, _ := p.Config["model_reasoning_effort"].(string)
				sandbox := map[string]string{"read-only": "readOnly", "workspace-write": "workspaceWrite", "danger-full-access": "dangerFullAccess"}[p.Sandbox]
				result = map[string]any{"thread": thread(), "cwd": p.CWD, "model": p.Model, "reasoningEffort": effort, "approvalPolicy": "never", "sandbox": map[string]string{"type": sandbox}}
			case "thread/read":
				result = map[string]any{"thread": thread()}
			case "turn/start":
				result = map[string]any{"turn": map[string]any{"id": subject, "status": "completed"}}
			default:
				panic("unexpected Codex request: " + q.Method)
			}
		}
		if e := write(map[string]any{"jsonrpc": "2.0", "id": q.ID, "result": result}); e != nil {
			return
		}
		if q.Method == "turn/start" {
			_ = write(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": subject, "turn": map[string]any{"id": subject, "status": "completed"}}})
		}
	}
}
func serveOpenCode() {
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		panic(e)
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"url": "http://" + l.Addr().String()})
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); l.Close() }()
	session := map[string]any{"id": ocSubject, "projectID": "fixture", "location": map[string]string{"directory": cwd()}, "model": map[string]string{"providerID": "fixture", "id": "model"}}
	_ = http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r.Method+" "+r.URL.Path, nil)
		w.Header().Set("Content-Type", "application/json")
		var result any
		switch {
		case r.URL.Path == "/api/model":
			result = map[string]any{"location": map[string]string{"directory": cwd()}, "data": []any{map[string]any{"id": "model", "providerID": "fixture", "name": "Fixture model", "enabled": true}}}
		case r.URL.Path == "/api/session" && r.Method == "GET":
			result = map[string]any{"data": []any{}, "cursor": map[string]any{"next": nil}}
		case r.URL.Path == "/api/session" && r.Method == "POST", r.URL.Path == "/api/session/"+ocSubject:
			result = map[string]any{"data": session}
		case r.URL.Path == "/api/session/active":
			result = map[string]any{"data": []any{}}
		case r.URL.Path == "/api/mcp":
			result = map[string]any{"data": map[string]any{"teamup": map[string]string{"status": "connected"}}}
		case strings.Contains(r.URL.Path, "/event"):
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"server.connected\",\"data\":{}}\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		default:
			w.WriteHeader(404)
			result = map[string]string{"error": "unsupported model-free fixture request"}
		}
		_ = json.NewEncoder(w).Encode(result)
	}))
}
