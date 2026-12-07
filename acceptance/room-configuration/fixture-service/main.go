//go:build acceptance

// Command fixture-service is the room-configuration acceptance service: a plugin service that
// holds its own service session, reads its configuration sections from the
// service context, follows /v1/events from the context's sequence, and appends
// every context and every frame it receives to a ledger file. It decides
// nothing; the test reads the ledger. Standard library only.
package main

import (
	"bufio"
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
			`{"ready":true,"operations":[{"id":"fixture.echo","version":1,"allowed_callers":["operator"]}]}`)
	}
	context := func() serviceContext {
		data, status, err := call(http.MethodGet, "/v1/session/service-context", "")
		var sc serviceContext
		if err != nil || status != http.StatusOK || json.Unmarshal(data, &sc) != nil {
			fatal(fmt.Errorf("service context: status %d err %v body %s", status, err, data))
		}
		record(map[string]any{"kind": "context", "body": json.RawMessage(data)})
		return sc
	}

	health()
	sc := context()
	dir := stateDir(sc)
	if dir == "" {
		fatal(fmt.Errorf("the plugin section carries no state_dir"))
	}
	var err error
	if ledger, err = os.OpenFile(filepath.Join(dir, "ledger.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err != nil {
		fatal(err)
	}
	record(map[string]any{"kind": "context", "body": sc})
	var sequence int64
	if sc.Config != nil {
		sequence = sc.Config.Sequence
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
	streamClient := &http.Client{Transport: client.Transport}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://teamup.local/v1/events?after_sequence=%d", sequence), nil)
	req.Header.Set("Authorization", "TeamupSession "+doc.SessionHandle)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := streamClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		fatal(fmt.Errorf("open event stream: %v", err))
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	var event string
	var data []string
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if event != "" || len(data) > 0 {
				joined := strings.Join(data, "\n")
				record(map[string]any{"kind": "frame", "event": event, "data": joined})
				if event == "durable.event" && strings.Contains(joined, `"config.changed"`) {
					context()
				}
			}
			event, data = "", nil
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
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
	fmt.Fprintln(os.Stderr, "config-fixture-service:", err)
	os.Exit(1)
}
