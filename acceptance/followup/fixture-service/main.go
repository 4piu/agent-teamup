//go:build acceptance

// Command fixture-service is the follow-up acceptance service for the plugin
// resource-change limiter (FUC-11). It holds its own service session, declares
// one published resource type, and posts a batch of changes whenever the test
// drops a command file into <state_dir>/cmd. It writes the exact status,
// Retry-After header and body to <state_dir>/out/<name>.json. It decides
// nothing. Standard library only.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type bootstrap struct {
	ProjectID           string `json:"project_id"`
	SocketPath          string `json:"socket_path"`
	PluginID            string `json:"plugin_id"`
	ServiceID           string `json:"service_id"`
	SessionHandle       string `json:"session_handle"`
	HeartbeatIntervalMS int64  `json:"heartbeat_interval_ms"`
}

type serviceContext struct {
	ServiceID string `json:"service_id"`
	Config    *struct {
		Revision string                     `json:"revision"`
		Sections map[string]json.RawMessage `json:"sections"`
		Sequence int64                      `json:"sequence"`
	} `json:"config"`
}

var (
	ledgerMu sync.Mutex
	ledger   *os.File
)

func main() {
	doc := readBootstrap()
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", doc.SocketPath)
		}}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	call := func(method, path, body string) ([]byte, int, http.Header, error) {
		req, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, strings.NewReader(body))
		if err != nil {
			return nil, 0, nil, err
		}
		req.Header.Set("Authorization", "TeamupSession "+doc.SessionHandle)
		req.Header.Set("Content-Type", "application/json")
		if method != http.MethodGet {
			req.Header.Set("Idempotency-Key", fmt.Sprintf("fu-svc-%d", time.Now().UnixNano()))
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, 0, nil, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		return data, resp.StatusCode, resp.Header, err
	}
	health := func() {
		_, _, _, _ = call(http.MethodPost, "/v1/services/"+doc.ServiceID+":health-and-operations",
			`{"ready":true,"operations":[{"id":"fixture.resource.read","version":1,"allowed_callers":["operator","agent"]}]}`)
	}
	health()
	data, status, _, err := call(http.MethodGet, "/v1/session/service-context", "")
	var sc serviceContext
	if err != nil || status != http.StatusOK || json.Unmarshal(data, &sc) != nil {
		fatal(fmt.Errorf("service context: status %d err %v body %s", status, err, data))
	}
	dir := stateDir(sc)
	if len(os.Args) > 1 && os.Args[1] != "" {
		dir = os.Args[1] // bridge manifest: the state directory comes from the command line
	}
	if dir == "" {
		fatal(fmt.Errorf("the plugin section carries no state_dir"))
	}
	for _, sub := range []string{"cmd", "out"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "session_handle"), []byte(doc.SessionHandle), 0o600); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "service_id"), []byte(doc.ServiceID), 0o600); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ready"), []byte("ready\n"), 0o600); err != nil {
		fatal(err)
	}
	go func() {
		ticker := time.NewTicker(time.Duration(doc.HeartbeatIntervalMS) * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				health()
			}
		}
	}()
	type command struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
		Start int    `json:"start"`
		// Kind "bridge" posts Count bridge messages to Channel/Recipient.
		Kind      string `json:"kind"`
		Channel   string `json:"channel"`
		Recipient string `json:"recipient"`
		// Kind "http" sends one request with this service's own session
		// (a fake worker host) and writes the status and body.
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	for ctx.Err() == nil {
		entries, _ := filepath.Glob(filepath.Join(dir, "cmd", "*.json"))
		for _, path := range entries {
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			_ = os.Remove(path)
			var c command
			if json.Unmarshal(raw, &c) != nil || c.Name == "" {
				continue
			}
			if c.Kind == "http" {
				body := ""
				if len(c.Body) > 0 {
					body = string(c.Body)
				}
				resp, code, _, err := call(c.Method, c.Path, body)
				out := map[string]any{"name": c.Name, "status": code, "body": string(resp)}
				if err != nil {
					out["error"] = err.Error()
				}
				enc, _ := json.Marshal(out)
				tmp := filepath.Join(dir, "out", c.Name+".tmp")
				_ = os.WriteFile(tmp, enc, 0o600)
				_ = os.Rename(tmp, filepath.Join(dir, "out", c.Name+".json"))
				continue
			}
			if c.Kind == "events" {
				// Read the service's own event stream for c.Count milliseconds and
				// write the raw frames to the answer file.
				seconds := time.Duration(c.Count) * time.Millisecond
				streamCtx, cancelStream := context.WithTimeout(ctx, seconds)
				req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, "http://teamup.local/v1/events?after_sequence=0", nil)
				req.Header.Set("Authorization", "TeamupSession "+doc.SessionHandle)
				req.Header.Set("Accept", "text/event-stream")
				var frames strings.Builder
				if resp, err := client.Do(req); err == nil {
					buf := make([]byte, 4096)
					for {
						n, rerr := resp.Body.Read(buf)
						frames.Write(buf[:n])
						if rerr != nil {
							break
						}
					}
					resp.Body.Close()
				}
				cancelStream()
				enc, _ := json.Marshal(map[string]any{"name": c.Name, "frames": frames.String()})
				tmp := filepath.Join(dir, "out", c.Name+".tmp")
				_ = os.WriteFile(tmp, enc, 0o600)
				_ = os.Rename(tmp, filepath.Join(dir, "out", c.Name+".json"))
				continue
			}
			if c.Kind == "bridge" {
				codes := map[string]int{}
				first := ""
				begin := time.Now()
				for i := 0; i < c.Count; i++ {
					payload, _ := json.Marshal(map[string]any{
						"channel_id": c.Channel, "recipient_member_ids": []string{c.Recipient}, "priority": "normal",
						"content":        map[string]any{"format": "text/plain", "text": fmt.Sprintf("bridge-%03d", i)},
						"external_actor": map[string]any{"external_system": "fu-fixture", "external_actor_ref": "actor-1"},
					})
					resp, code, _, err := call(http.MethodPost, "/v1/bridge/messages", string(payload))
					key := fmt.Sprint(code)
					if err != nil {
						key = "error"
					}
					codes[key]++
					if code >= 300 && first == "" {
						first = string(resp)
					}
				}
				enc, _ := json.Marshal(map[string]any{"name": c.Name, "codes": codes, "first_refusal": first, "elapsed_ms": time.Since(begin).Milliseconds()})
				tmp := filepath.Join(dir, "out", c.Name+".tmp")
				_ = os.WriteFile(tmp, enc, 0o600)
				_ = os.Rename(tmp, filepath.Join(dir, "out", c.Name+".json"))
				continue
			}
			changes := make([]map[string]any, 0, c.Count)
			for i := 0; i < c.Count; i++ {
				changes = append(changes, map[string]any{"resource_type": "fixture_item", "resource_id": fmt.Sprintf("item_%d", c.Start+i), "revision": 1})
			}
			body, _ := json.Marshal(map[string]any{"changes": changes})
			resp, code, header, err := call(http.MethodPost, "/v1/services/"+doc.ServiceID+"/changes", string(body))
			out := map[string]any{"name": c.Name, "count": c.Count, "status": code, "retry_after_header": header.Get("Retry-After"), "body": json.RawMessage(resp)}
			if err != nil {
				out["error"] = err.Error()
				out["body"] = json.RawMessage("null")
			}
			if !json.Valid(resp) {
				out["body"] = string(resp)
			}
			enc, _ := json.Marshal(out)
			tmp := filepath.Join(dir, "out", c.Name+".tmp")
			_ = os.WriteFile(tmp, enc, 0o600)
			_ = os.Rename(tmp, filepath.Join(dir, "out", c.Name+".json"))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// stateDir finds the ledger directory in the plugin's own section.
func stateDir(sc serviceContext) string {
	if sc.Config == nil {
		return ""
	}
	var own struct {
		StateDir string `json:"state_dir"`
	}
	if raw, ok := sc.Config.Sections["plugin"]; ok && json.Unmarshal(raw, &own) == nil {
		return own.StateDir
	}
	return ""
}

func readBootstrap() bootstrap {
	var fd int
	if _, err := fmt.Sscanf(os.Getenv("TEAMUP_BOOTSTRAP_FD"), "%d", &fd); err != nil || fd < 3 {
		fatal(fmt.Errorf("TEAMUP_BOOTSTRAP_FD is missing or invalid"))
	}
	file := os.NewFile(uintptr(fd), "teamup-bootstrap")
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 64<<10))
	if err != nil {
		fatal(err)
	}
	var doc bootstrap
	if err := json.Unmarshal(data, &doc); err != nil || doc.SocketPath == "" || doc.ServiceID == "" || doc.SessionHandle == "" || doc.HeartbeatIntervalMS <= 0 {
		fatal(fmt.Errorf("bootstrap document is incomplete: %v", err))
	}
	return doc
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "fu-fixture-service:", err)
	os.Exit(1)
}
