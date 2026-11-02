// Command fixture-bridge is an independently built public-wire conformance
// client. It intentionally imports only the Go standard library.
package main

import (
	"bufio"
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
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const maxDocumentBytes = 2 << 20

type bootstrapDocument struct {
	ProtocolVersion     int    `json:"protocol_version"`
	ProjectID           string `json:"project_id"`
	SocketPath          string `json:"socket_path"`
	PluginID            string `json:"plugin_id"`
	ServiceID           string `json:"service_id"`
	ConfigPath          string `json:"config_path,omitempty"`
	DataPath            string `json:"data_path"`
	SessionHandle       string `json:"session_handle"`
	ExpiresAt           string `json:"expires_at"`
	HeartbeatIntervalMS int64  `json:"heartbeat_interval_ms"`
}

type fixtureConfig struct {
	ControlSocket  string `json:"control_socket"`
	FenceProbeFile string `json:"fence_probe_file,omitempty"`
}

type wireRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Body    json.RawMessage   `json:"body,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

type wireResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
}

type concurrentRequest struct {
	Request wireRequest `json:"request"`
	Count   int         `json:"count"`
}

type sseRequest struct {
	Path           string       `json:"path"`
	Count          int          `json:"count"`
	AfterOpen      *wireRequest `json:"after_open,omitempty"`
	AfterOpenCount int          `json:"after_open_count,omitempty"`
}

type sseEvent struct {
	ID    string          `json:"id,omitempty"`
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

type bridgeFixture struct {
	document bootstrapDocument
	client   *http.Client
	paused   atomic.Bool
}

func main() {
	document, err := readBootstrap()
	if err != nil {
		fatal(err)
	}
	config, err := readConfig(document.ConfigPath)
	if err != nil {
		fatal(err)
	}
	if err := os.Remove(config.ControlSocket); err != nil && !errors.Is(err, os.ErrNotExist) {
		fatal(err)
	}
	listener, err := net.Listen("unix", config.ControlSocket)
	if err != nil {
		fatal(fmt.Errorf("listen on control socket: %w", err))
	}
	defer func() { listener.Close(); os.Remove(config.ControlSocket) }()
	if err := os.Chmod(config.ControlSocket, 0o600); err != nil {
		fatal(err)
	}

	fixture := &bridgeFixture{document: document, client: unixClient(document.SocketPath, 5*time.Second)}
	defer fixture.client.CloseIdleConnections()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if _, err := fixture.publish(ctx); err != nil {
		fatal(err)
	}

	server := &http.Server{Handler: fixture.routes(), ReadHeaderTimeout: time.Second}
	serveDone := make(chan error, 1)
	go func() { serveDone <- server.Serve(listener) }()
	ticker := time.NewTicker(time.Duration(document.HeartbeatIntervalMS) * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = server.Shutdown(shutdownCtx)
			cancel()
			if config.FenceProbeFile != "" {
				status, probeErr := fixture.publish(context.Background())
				if probeErr != nil {
					fatal(probeErr)
				}
				if err := os.WriteFile(config.FenceProbeFile, []byte(strconv.Itoa(status)+"\n"), 0o600); err != nil {
					fatal(err)
				}
			}
			return
		case err := <-serveDone:
			if !errors.Is(err, http.ErrServerClosed) {
				fatal(err)
			}
			return
		case <-ticker.C:
			if fixture.paused.Load() {
				continue
			}
			if _, err := fixture.publish(ctx); err != nil && ctx.Err() == nil {
				fatal(err)
			}
		}
	}
}

func (fixture *bridgeFixture) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /control/bootstrap", func(writer http.ResponseWriter, _ *http.Request) {
		writeJSON(writer, http.StatusOK, map[string]any{"project_id": fixture.document.ProjectID,
			"plugin_id": fixture.document.PluginID, "service_id": fixture.document.ServiceID,
			"expires_at": fixture.document.ExpiresAt})
	})
	mux.HandleFunc("POST /control/request", func(writer http.ResponseWriter, request *http.Request) {
		var input wireRequest
		if err := decodeStrict(request.Body, &input); err != nil {
			writeControlError(writer, err)
			return
		}
		result, err := fixture.do(request.Context(), input, true)
		if err != nil {
			writeControlError(writer, err)
			return
		}
		writeJSON(writer, http.StatusOK, result)
	})
	mux.HandleFunc("POST /control/concurrent", func(writer http.ResponseWriter, request *http.Request) {
		var input concurrentRequest
		if err := decodeStrict(request.Body, &input); err != nil || input.Count < 2 || input.Count > 16 {
			writeControlError(writer, errors.New("count must be between 2 and 16"))
			return
		}
		results := make([]wireResponse, input.Count)
		errorsByIndex := make([]error, input.Count)
		var group sync.WaitGroup
		for index := range results {
			group.Add(1)
			go func() {
				defer group.Done()
				results[index], errorsByIndex[index] = fixture.do(request.Context(), input.Request, true)
			}()
		}
		group.Wait()
		for _, err := range errorsByIndex {
			if err != nil {
				writeControlError(writer, err)
				return
			}
		}
		writeJSON(writer, http.StatusOK, map[string]any{"responses": results})
	})
	mux.HandleFunc("POST /control/lost-response-replay", func(writer http.ResponseWriter, request *http.Request) {
		var input wireRequest
		if err := decodeStrict(request.Body, &input); err != nil {
			writeControlError(writer, err)
			return
		}
		first, err := fixture.do(request.Context(), input, false)
		if err != nil {
			writeControlError(writer, err)
			return
		}
		replay, err := fixture.do(request.Context(), input, true)
		if err != nil {
			writeControlError(writer, err)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"first_status": first.Status, "replay": replay})
	})
	mux.HandleFunc("POST /control/sse", func(writer http.ResponseWriter, request *http.Request) {
		var input sseRequest
		if err := decodeStrict(request.Body, &input); err != nil || input.Count < 0 || input.Count > 128 {
			writeControlError(writer, errors.New("count must be between 0 and 128"))
			return
		}
		var responses []wireResponse
		var afterOpen func() error
		if input.AfterOpen != nil {
			n := input.AfterOpenCount
			if n == 0 {
				n = 1
			}
			if n < 1 || n > 16 || input.Count < 2 {
				writeControlError(writer, errors.New("invalid after-open action"))
				return
			}
			afterOpen = func() error {
				responses = make([]wireResponse, n)
				errorsByIndex := make([]error, n)
				var group sync.WaitGroup
				for i := range responses {
					group.Add(1)
					go func() {
						defer group.Done()
						responses[i], errorsByIndex[i] = fixture.do(request.Context(), *input.AfterOpen, true)
					}()
				}
				group.Wait()
				for _, err := range errorsByIndex {
					if err != nil {
						return err
					}
				}
				return nil
			}
		}
		events, headers, err := fixture.readSSE(request.Context(), input.Path, input.Count, afterOpen)
		if err != nil {
			writeControlError(writer, err)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"events": events, "headers": headers, "responses": responses})
	})
	mux.HandleFunc("POST /control/health", func(writer http.ResponseWriter, request *http.Request) {
		var input struct {
			Paused bool `json:"paused"`
		}
		if err := decodeStrict(request.Body, &input); err != nil {
			writeControlError(writer, err)
			return
		}
		fixture.paused.Store(input.Paused)
		writeJSON(writer, http.StatusOK, map[string]bool{"paused": input.Paused})
	})
	return mux
}

func (fixture *bridgeFixture) do(ctx context.Context, input wireRequest, readBody bool) (wireResponse, error) {
	if input.Method == "" || !strings.HasPrefix(input.Path, "/v1/") || strings.Contains(input.Path, "//") {
		return wireResponse{}, errors.New("invalid public request")
	}
	var body io.Reader
	if len(input.Body) != 0 {
		body = bytes.NewReader(input.Body)
	}
	req, err := http.NewRequestWithContext(ctx, input.Method, "http://teamup.local"+input.Path, body)
	if err != nil {
		return wireResponse{}, err
	}
	req.Header.Set("Authorization", "TeamupSession "+fixture.document.SessionHandle)
	if len(input.Body) != 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, value := range input.Headers {
		req.Header.Set(name, value)
	}
	response, err := fixture.client.Do(req)
	if err != nil {
		return wireResponse{}, err
	}
	defer response.Body.Close()
	result := wireResponse{Status: response.StatusCode, Headers: selectedHeaders(response.Header)}
	if !readBody {
		return result, nil
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxDocumentBytes+1))
	if err != nil {
		return wireResponse{}, err
	}
	if len(data) > maxDocumentBytes {
		return wireResponse{}, errors.New("response too large")
	}
	if len(bytes.TrimSpace(data)) != 0 {
		result.Body = append(json.RawMessage(nil), data...)
	}
	return result, nil
}

func (fixture *bridgeFixture) readSSE(ctx context.Context, path string, count int, afterOpen func() error) ([]sseEvent, map[string]string, error) {
	if !strings.HasPrefix(path, "/v1/events?") {
		return nil, nil, errors.New("invalid event path")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://teamup.local"+path, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "TeamupSession "+fixture.document.SessionHandle)
	req.Header.Set("Accept", "text/event-stream")
	response, err := fixture.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, selectedHeaders(response.Header), fmt.Errorf("event stream status %d: %s", response.StatusCode, data)
	}
	reader := bufio.NewReader(response.Body)
	events := make([]sseEvent, 0, max(count, 1))
	for count == 0 || len(events) < count {
		var event sseEvent
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil && count == 0 && errors.Is(readErr, io.EOF) {
				return events, selectedHeaders(response.Header), nil
			}
			if readErr != nil {
				return nil, nil, readErr
			}
			line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
			if line == "" {
				break
			}
			switch {
			case strings.HasPrefix(line, "id: "):
				event.ID = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				event.Event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				event.Data = json.RawMessage(strings.TrimPrefix(line, "data: "))
			}
		}
		if event.Event != "" {
			events = append(events, event)
		}
		if len(events) == 1 && afterOpen != nil {
			if events[0].Event != "live.snapshot" {
				return nil, nil, errors.New("service stream did not start with its snapshot")
			}
			if err := afterOpen(); err != nil {
				return nil, nil, err
			}
			afterOpen = nil
		}
	}
	return events, selectedHeaders(response.Header), nil
}

func (fixture *bridgeFixture) publish(ctx context.Context) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://teamup.local/v1/services/"+fixture.document.ServiceID+":health-and-operations",
		strings.NewReader(`{"ready":true,"operations":[{"id":"fixture.resource.read","version":1,"allowed_callers":["operator","agent"]}]}`))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "TeamupSession "+fixture.document.SessionHandle)
	request.Header.Set("Content-Type", "application/json")
	response, err := fixture.client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusUnauthorized {
		return response.StatusCode, fmt.Errorf("health status %d", response.StatusCode)
	}
	return response.StatusCode, nil
}

func selectedHeaders(header http.Header) map[string]string {
	result := map[string]string{}
	for _, name := range []string{"Content-Type", "Cache-Control", "Teamup-Session-Expires-At"} {
		if value := header.Get(name); value != "" {
			result[name] = value
		}
	}
	return result
}

func readBootstrap() (bootstrapDocument, error) {
	fd, err := strconv.Atoi(os.Getenv("TEAMUP_BOOTSTRAP_FD"))
	if err != nil || fd < 3 {
		return bootstrapDocument{}, errors.New("TEAMUP_BOOTSTRAP_FD is missing or invalid")
	}
	file := os.NewFile(uintptr(fd), "teamup-bootstrap")
	if file == nil {
		return bootstrapDocument{}, errors.New("bootstrap descriptor unavailable")
	}
	defer file.Close()
	var document bootstrapDocument
	if err := decodeStrict(io.LimitReader(file, 64<<10), &document); err != nil {
		return document, err
	}
	if document.ProtocolVersion != 2 || document.ProjectID == "" || document.SocketPath == "" || document.PluginID == "" ||
		document.ServiceID == "" || document.SessionHandle == "" || document.ConfigPath == "" || document.HeartbeatIntervalMS <= 0 {
		return document, errors.New("bootstrap document is incomplete")
	}
	return document, nil
}

func readConfig(path string) (fixtureConfig, error) {
	file, err := os.Open(filepath.Join(path, "config.json"))
	if err != nil {
		return fixtureConfig{}, err
	}
	defer file.Close()
	var config fixtureConfig
	if err := decodeStrict(io.LimitReader(file, 64<<10), &config); err != nil {
		return config, err
	}
	if config.ControlSocket == "" {
		return config, errors.New("control_socket is required")
	}
	return config, nil
}

func decodeStrict(reader io.Reader, target any) error {
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("JSON contains trailing data")
	}
	return nil
}

func unixClient(socket string, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}}
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(value)
}

func writeControlError(writer http.ResponseWriter, err error) {
	writeJSON(writer, http.StatusBadRequest, map[string]string{"error": err.Error()})
}
func fatal(err error) { _, _ = fmt.Fprintln(os.Stderr, "fixture-bridge:", err); os.Exit(1) }
