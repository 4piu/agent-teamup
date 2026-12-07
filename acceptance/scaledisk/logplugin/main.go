// Command logplugin is the SCALEDISK log-writing service (derived from the room-configuration fixture service): a plugin service that
// holds its own service session, reads its configuration sections from the
// service context, follows /v1/events from the context's sequence, and appends
// every context and every frame it receives to a ledger file. It decides
// nothing; the test reads the ledger. Standard library only.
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

var lastContext string

var (
	ledgerMu sync.Mutex
	ledger   *os.File
)

func main() {
	doc := readBootstrap()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", doc.SocketPath)
		}}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	call := func(method, path, body string) ([]byte, int, error) {
		req, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, strings.NewReader(body))
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "TeamupSession "+doc.SessionHandle)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return data, resp.StatusCode, err
	}
	health := func() {
		_, _, _ = call(http.MethodPost, "/v1/services/"+doc.ServiceID+":health-and-operations",
			`{"ready":true,"operations":[{"id":"logplugin.echo","version":1,"allowed_callers":["operator"]}]}`)
	}
	context := func() serviceContext {
		data, status, err := call(http.MethodGet, "/v1/session/service-context", "")
		var sc serviceContext
		if err != nil || status != http.StatusOK || json.Unmarshal(data, &sc) != nil {
			fatal(fmt.Errorf("service context: status %d err %v body %s", status, err, data))
		}
		lastContext = string(data)
		record(map[string]any{"kind": "context", "body": json.RawMessage(data)})
		return sc
	}

	health()
	sc := context()
	dir := stateDir(sc)
	if dir == "" {
		fatal(fmt.Errorf("the plugin section carries no state_dir; context: %.600s", lastContext))
	}
	var err error
	if ledger, err = os.OpenFile(filepath.Join(dir, "ledger.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err != nil {
		fatal(err)
	}
	record(map[string]any{"kind": "context", "body": sc})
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
	pump(ctx, dir)
}

// pump follows <state>/cmd (one JSON command per line) and writes to stderr,
// the stream the plugin host logs to logs/plugins/<plugin_id>.stderr.log.
func pump(ctx context.Context, dir string) {
	var offset int64
	var seq int
	for ctx.Err() == nil {
		time.Sleep(50 * time.Millisecond)
		data, err := os.ReadFile(filepath.Join(dir, "cmd"))
		if err != nil || int64(len(data)) <= offset {
			continue
		}
		chunk := data[offset:]
		end := strings.LastIndexByte(string(chunk), '\n')
		if end < 0 {
			continue
		}
		offset += int64(end + 1)
		for _, raw := range strings.Split(string(chunk[:end]), "\n") {
			var c struct {
				Op    string `json:"op"`
				N     int    `json:"n"`
				Bytes int    `json:"bytes"`
				Tag   string `json:"tag"`
			}
			if json.Unmarshal([]byte(raw), &c) != nil {
				continue
			}
			switch c.Op {
			case "lines":
				for i := 0; i < c.N; i++ {
					seq++
					head := fmt.Sprintf("%s %08d ", c.Tag, seq)
					fmt.Fprintln(os.Stderr, head+strings.Repeat("x", max(0, c.Bytes-len(head))))
				}
			case "raw":
				os.Stderr.WriteString(strings.Repeat("r", c.Bytes))
			case "panic":
				panic("scaledisk-test-panic " + c.Tag)
			}
			ack, _ := os.OpenFile(filepath.Join(dir, "ack"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			fmt.Fprintf(ack, "%s %d\n", c.Op, seq)
			ack.Close()
		}
	}
}

// stateDir finds the ledger directory in the plugin's own section.
func stateDir(sc serviceContext) string {
	if sc.Config == nil {
		return ""
	}
	for _, raw := range sc.Config.Sections {
		var own struct {
			StateDir string `json:"state_dir"`
		}
		if json.Unmarshal(raw, &own) == nil && own.StateDir != "" {
			return own.StateDir
		}
	}
	return ""
}

func record(entry map[string]any) {
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	if ledger == nil {
		return
	}
	entry["at"] = time.Now().UTC().Format(time.RFC3339Nano)
	data, _ := json.Marshal(entry)
	_, _ = ledger.Write(append(data, '\n'))
	_ = ledger.Sync()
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
	fmt.Fprintln(os.Stderr, "sd-logplugin:", err)
	os.Exit(1)
}
