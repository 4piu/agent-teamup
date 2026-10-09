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
	"os/exec"
	"time"
)

type runtimeDiscovery struct {
	ProjectID         string `json:"project_id"`
	State             string `json:"state"`
	PID               int    `json:"pid"`
	SocketPath        string `json:"socket_path"`
	ProcessStartTicks uint64 `json:"process_start_ticks"`
	ProtocolVersion   int    `json:"protocol_version"`
	Compatibility     string `json:"compatibility"`
	Reachable         bool   `json:"reachable"`
	LiveDataAvailable bool   `json:"live_data_available"`
	OnDemand          bool   `json:"on_demand"`
	ManualHold        bool   `json:"manual_hold"`
	// S1: the idle fields are always present, as explicit nulls when
	// unavailable.
	Phase          *string          `json:"phase"`
	LastUseAt      *string          `json:"last_use_at"`
	IdleDeadlineAt *string          `json:"idle_deadline_at"`
	WorkHolds      *json.RawMessage `json:"work_holds"`
}

// The intent header. Every fixture request is passive unless it models a
// model-facing tool call (join, bootstrap, send), which is a use.
const (
	intentHeader  = "Teamup-Intent"
	intentUse     = "use"
	intentPassive = "passive"
)

// useHeaders marks a request as a use, keeping any other headers.
func useHeaders(extra map[string]string) map[string]string {
	headers := map[string]string{intentHeader: intentUse}
	for name, value := range extra {
		headers[name] = value
	}
	return headers
}

type publicClient struct {
	projectID string
	http      *http.Client
}

func discoverRuntime(teamup, project string) (runtimeDiscovery, error) {
	command := exec.Command(teamup, "server", "ensure", "--json")
	command.Dir = project
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return runtimeDiscovery{}, errors.New("teamup server ensure failed")
	}
	decoder := json.NewDecoder(bytes.NewReader(stdout.Bytes()))
	decoder.DisallowUnknownFields()
	var value runtimeDiscovery
	if err := decoder.Decode(&value); err != nil || ensureJSONEOF(decoder) != nil {
		return runtimeDiscovery{}, errors.New("invalid teamup server discovery")
	}
	if value.ProjectID == "" || value.State != "running" || value.Phase == nil ||
		value.Compatibility != "compatible" || !value.Reachable || !value.LiveDataAvailable ||
		value.SocketPath != fmt.Sprintf("@teamup-v1-u%d-%s", os.Geteuid(), value.ProjectID) {
		return runtimeDiscovery{}, fmt.Errorf("incomplete teamup server discovery (project=%t state=%q socket=%t)",
			value.ProjectID != "", value.State, value.SocketPath != "")
	}
	return value, nil
}

func newPublicClient(discovery runtimeDiscovery) *publicClient {
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", discovery.SocketPath)
	}}
	return &publicClient{projectID: discovery.ProjectID, http: &http.Client{Transport: transport, Timeout: 5 * time.Second}}
}

type apiFailure struct {
	Status int
	Code   string
}

func (failure *apiFailure) Error() string {
	return fmt.Sprintf("Teamup API status %d code %s", failure.Status, failure.Code)
}

func (client *publicClient) request(ctx context.Context, method, path string, body []byte, handle string, target any) error {
	return client.requestHeaders(ctx, method, path, body, handle, nil, target)
}

func (client *publicClient) requestHeaders(ctx context.Context, method, path string, body []byte, handle string, headers map[string]string, target any) error {
	request, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if len(body) != 0 {
		request.Header.Set("Content-Type", "application/json")
	}
	if handle != "" {
		request.Header.Set("Authorization", "TeamupSession "+handle)
	}
	request.Header.Set(intentHeader, intentPassive)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var envelope struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(data, &envelope)
		return &apiFailure{Status: response.StatusCode, Code: envelope.Error.Code}
	}
	if target == nil || response.StatusCode == http.StatusNoContent {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	return ensureJSONEOF(decoder)
}
