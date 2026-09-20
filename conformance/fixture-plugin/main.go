// Command fixture-plugin is the independently built R6 conformance service.
// It intentionally imports only the Go standard library.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const maxBootstrapBytes = 64 << 10

type bootstrapDocument struct {
	ProtocolVersion     int      `json:"protocol_version"`
	ProjectID           string   `json:"project_id"`
	SocketPath          string   `json:"socket_path"`
	PluginID            string   `json:"plugin_id"`
	ServiceID           string   `json:"service_id"`
	Permissions         []string `json:"permissions"`
	ConfigPath          string   `json:"config_path,omitempty"`
	SessionHandle       string   `json:"session_handle"`
	ExpiresAt           string   `json:"expires_at"`
	HeartbeatIntervalMS int64    `json:"heartbeat_interval_ms"`
}

func main() {
	document, err := readBootstrap()
	if err != nil {
		fatal(err)
	}
	client := unixClient(document.SocketPath)
	defer client.CloseIdleConnections()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := publish(ctx, client, document); err != nil {
		fatal(err)
	}
	if marker := os.Getenv("TEAMUP_FIXTURE_STARTED_FILE"); marker != "" {
		if err := os.WriteFile(marker, []byte("started\n"), 0o600); err != nil {
			fatal(err)
		}
	}
	interval := time.Duration(document.HeartbeatIntervalMS) * time.Millisecond
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := publish(ctx, client, document); err != nil && ctx.Err() == nil {
				fatal(err)
			}
		}
	}
}

func readBootstrap() (bootstrapDocument, error) {
	fdText := os.Getenv("TEAMUP_BOOTSTRAP_FD")
	fd, err := strconv.Atoi(fdText)
	if err != nil || fd < 3 {
		return bootstrapDocument{}, errors.New("TEAMUP_BOOTSTRAP_FD is missing or invalid")
	}
	file := os.NewFile(uintptr(fd), "teamup-bootstrap")
	if file == nil {
		return bootstrapDocument{}, errors.New("bootstrap descriptor is unavailable")
	}
	defer file.Close()
	limited := io.LimitReader(file, maxBootstrapBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return bootstrapDocument{}, fmt.Errorf("read bootstrap: %w", err)
	}
	if len(data) == 0 || len(data) > maxBootstrapBytes {
		return bootstrapDocument{}, errors.New("bootstrap document is missing or too large")
	}
	var document bootstrapDocument
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return bootstrapDocument{}, fmt.Errorf("decode bootstrap: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return bootstrapDocument{}, errors.New("bootstrap document contains trailing JSON")
	}
	if document.ProtocolVersion != 1 || document.ProjectID == "" || document.SocketPath == "" ||
		document.PluginID == "" || document.ServiceID == "" || document.SessionHandle == "" ||
		document.ExpiresAt == "" || document.HeartbeatIntervalMS <= 0 {
		return bootstrapDocument{}, errors.New("bootstrap document is incomplete")
	}
	if _, err := time.Parse(time.RFC3339Nano, document.ExpiresAt); err != nil {
		return bootstrapDocument{}, errors.New("bootstrap expiry is invalid")
	}
	return document, nil
}

func unixClient(socketPath string) *http.Client {
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}
	return &http.Client{Transport: transport, Timeout: 3 * time.Second}
}

func publish(ctx context.Context, client *http.Client, document bootstrapDocument) error {
	body := `{"ready":true,"operations":[{"id":"fixture.echo","version":1,"allowed_callers":["agent","operator"]}]}`
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://teamup.local/v1/services/"+document.ServiceID+":health-and-operations", strings.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "TeamupSession "+document.SessionHandle)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("publish health: %w", err)
	}
	defer response.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 4097))
	if readErr != nil {
		return fmt.Errorf("read health response: %w", readErr)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("publish health: status %d: %s", response.StatusCode, responseBody)
	}
	return nil
}

func fatal(err error) {
	_, _ = fmt.Fprintln(os.Stderr, "fixture-plugin:", err)
	os.Exit(1)
}
