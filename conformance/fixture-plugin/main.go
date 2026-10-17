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
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const maxBootstrapBytes = 64 << 10

var errExitAfterEffect = errors.New("fixture requested exit after effect")

type bootstrapDocument struct {
	ProtocolVersion     int    `json:"protocol_version"`
	ProjectID           string `json:"project_id"`
	SocketPath          string `json:"socket_path"`
	PluginID            string `json:"plugin_id"`
	ServiceID           string `json:"service_id"`
	ConfigPath          string `json:"config_path,omitempty"`
	SessionHandle       string `json:"session_handle"`
	ExpiresAt           string `json:"expires_at"`
	HeartbeatIntervalMS int64  `json:"heartbeat_interval_ms"`
}

type fixtureConfig struct {
	StartedFile        string `json:"started_file,omitempty"`
	EffectsFile        string `json:"effects_file,omitempty"`
	ClaimedFile        string `json:"claimed_file,omitempty"`
	ClaimEnableFile    string `json:"claim_enable_file,omitempty"`
	FenceProbeFile     string `json:"fence_probe_file,omitempty"`
	BoundaryReportFile string `json:"boundary_report_file,omitempty"`
	ClaimIntervalMS    int64  `json:"claim_interval_ms,omitempty"`
}

func main() {
	// This registration-only sentinel intentionally runs before bootstrap. The
	// process host strips it, while the registry conformance test uses it to
	// prove that merely inspecting a manifest never executes the entrypoint.
	if marker := os.Getenv("TEAMUP_FIXTURE_EXECUTION_SENTINEL"); marker != "" {
		if err := os.WriteFile(marker, []byte("executed\n"), 0o600); err != nil {
			fatal(err)
		}
	}
	document, err := readBootstrap()
	if err != nil {
		fatal(err)
	}
	config, err := readConfig(document.ConfigPath)
	if err != nil {
		fatal(err)
	}
	if config.BoundaryReportFile != "" {
		if err := writeBoundaryReport(config.BoundaryReportFile, document); err != nil {
			fatal(err)
		}
	}
	client := unixClient(document.SocketPath)
	defer client.CloseIdleConnections()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := publish(ctx, client, document); err != nil {
		fatal(err)
	}
	if marker := config.StartedFile; marker != "" {
		if err := os.WriteFile(marker, []byte("started\n"), 0o600); err != nil {
			fatal(err)
		}
	}
	commandInterval := 20 * time.Millisecond
	if config.ClaimIntervalMS != 0 {
		commandInterval = time.Duration(config.ClaimIntervalMS) * time.Millisecond
	}
	commandTicker := time.NewTicker(commandInterval)
	defer commandTicker.Stop()
	interval := time.Duration(document.HeartbeatIntervalMS) * time.Millisecond
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			if config.FenceProbeFile != "" {
				if err := probeFencedSession(client, document, config.FenceProbeFile); err != nil {
					fatal(err)
				}
			}
			return
		case <-ticker.C:
			if err := publish(ctx, client, document); err != nil && ctx.Err() == nil {
				fatal(err)
			}
		case <-commandTicker.C:
			if gate := config.ClaimEnableFile; gate != "" {
				if _, err := os.Stat(gate); errors.Is(err, os.ErrNotExist) {
					continue
				} else if err != nil {
					fatal(fmt.Errorf("inspect claim gate: %w", err))
				}
			}
			if err := claimAndExecute(ctx, client, document, config); errors.Is(err, errExitAfterEffect) {
				return
			} else if err != nil && ctx.Err() == nil {
				fatal(err)
			}
		}
	}
}

func writeBoundaryReport(path string, document bootstrapDocument) error {
	report := struct {
		PID           int      `json:"pid"`
		SessionHandle string   `json:"session_handle"`
		Arguments     []string `json:"arguments"`
		Environment   []string `json:"environment"`
		ConfigPath    string   `json:"config_path"`
	}{
		PID: os.Getpid(), SessionHandle: document.SessionHandle,
		Arguments: append([]string(nil), os.Args...), Environment: append([]string(nil), os.Environ()...),
		ConfigPath: document.ConfigPath,
	}
	data, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("encode boundary report: %w", err)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".teamup-boundary-*")
	if err != nil {
		return fmt.Errorf("create boundary report: %w", err)
	}
	temporaryPath := file.Name()
	defer os.Remove(temporaryPath)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return fmt.Errorf("protect boundary report: %w", err)
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return fmt.Errorf("write boundary report: %w", err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return fmt.Errorf("sync boundary report: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close boundary report: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("publish boundary report: %w", err)
	}
	return nil
}

func probeFencedSession(client *http.Client, document bootstrapDocument, outputPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	body := `{"ready":true,"operations":[]}`
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://teamup.local/v1/services/"+document.ServiceID+":health-and-operations", strings.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "TeamupSession "+document.SessionHandle)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("probe fenced session: %w", err)
	}
	response.Body.Close()
	return os.WriteFile(outputPath, []byte(strconv.Itoa(response.StatusCode)+"\n"), 0o600)
}

func readConfig(path string) (fixtureConfig, error) {
	if path == "" {
		return fixtureConfig{}, nil
	}
	data, err := os.ReadFile(filepath.Join(path, "config.json"))
	if err != nil {
		return fixtureConfig{}, fmt.Errorf("read config: %w", err)
	}
	var config fixtureConfig
	if err := decodeStrict(data, &config); err != nil {
		return fixtureConfig{}, fmt.Errorf("decode config: %w", err)
	}
	if config.ClaimIntervalMS < 0 || config.ClaimIntervalMS > 10_000 {
		return fixtureConfig{}, errors.New("claim_interval_ms must be between 1 and 10000 when set")
	}
	return config, nil
}

type commandEnvelope struct {
	Command struct {
		ID          string          `json:"command_id"`
		OperationID string          `json:"operation_id"`
		Arguments   json.RawMessage `json:"arguments"`
	} `json:"command"`
}

type echoArguments struct {
	Text     string `json:"text"`
	Behavior string `json:"behavior,omitempty"`
}

func claimAndExecute(ctx context.Context, client *http.Client, document bootstrapDocument, config fixtureConfig) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://teamup.local/v1/service-commands:claim", nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "TeamupSession "+document.SessionHandle)
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("claim command: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	response.Body.Close()
	if readErr != nil {
		return fmt.Errorf("read claim response: %w", readErr)
	}
	if response.StatusCode == http.StatusNoContent {
		return nil
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("claim command: status %d: %s", response.StatusCode, data)
	}
	var envelope commandEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Command.ID == "" {
		return errors.New("claim command returned invalid JSON")
	}
	if envelope.Command.OperationID != "fixture.echo" {
		return reportFailure(ctx, client, document, envelope.Command.ID, "unsupported_operation", "fixture does not implement the operation")
	}
	var arguments echoArguments
	if err := decodeStrict(envelope.Command.Arguments, &arguments); err != nil {
		return reportFailure(ctx, client, document, envelope.Command.ID, "invalid_arguments", "fixture could not decode the arguments")
	}
	if marker := config.ClaimedFile; marker != "" {
		if err := os.WriteFile(marker, []byte(envelope.Command.ID+"\n"), 0o600); err != nil {
			return fmt.Errorf("write claim marker: %w", err)
		}
	}
	if ledger := config.EffectsFile; ledger != "" {
		file, err := os.OpenFile(ledger, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("open effect ledger: %w", err)
		}
		_, writeErr := fmt.Fprintln(file, envelope.Command.ID)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			return fmt.Errorf("write effect ledger: %w", errors.Join(writeErr, closeErr))
		}
	}
	switch arguments.Behavior {
	case "", "echo":
		return reportSuccess(ctx, client, document, envelope.Command.ID, arguments.Text)
	case "fail":
		return reportFailure(ctx, client, document, envelope.Command.ID, "fixture_failure", "fixture reported a definite failure")
	case "exit_after_effect":
		return errExitAfterEffect
	case "hang_after_effect":
		<-ctx.Done()
		return ctx.Err()
	default:
		return reportFailure(ctx, client, document, envelope.Command.ID, "invalid_behavior", "fixture behavior is unsupported")
	}
}

func reportSuccess(ctx context.Context, client *http.Client, document bootstrapDocument, commandID, text string) error {
	body, err := json.Marshal(map[string]any{"report_key": "report-" + commandID, "kind": "ordinary", "outcome": "succeeded", "result": map[string]string{"text": text}})
	if err != nil {
		return err
	}
	return report(ctx, client, document, commandID, body)
}

func reportFailure(ctx context.Context, client *http.Client, document bootstrapDocument, commandID, code, summary string) error {
	body, err := json.Marshal(map[string]any{"report_key": "report-" + commandID, "kind": "ordinary", "outcome": "failed", "failure_code": code, "failure_summary": summary})
	if err != nil {
		return err
	}
	return report(ctx, client, document, commandID, body)
}

func report(ctx context.Context, client *http.Client, document bootstrapDocument, commandID string, body []byte) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://teamup.local/v1/service-commands/"+commandID+":report-result", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "TeamupSession "+document.SessionHandle)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("report command: %w", err)
	}
	defer response.Body.Close()
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if readErr != nil {
		return fmt.Errorf("read report response: %w", readErr)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("report command: status %d: %s", response.StatusCode, responseBody)
	}
	return nil
}

func decodeStrict(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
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
	if err := decodeStrict(data, &document); err != nil {
		return bootstrapDocument{}, fmt.Errorf("decode bootstrap: %w", err)
	}
	if document.ProtocolVersion != 2 || document.ProjectID == "" || document.SocketPath == "" ||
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
