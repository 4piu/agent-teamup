package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"sync"
	"time"

	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

const (
	localRequestTimeout  = 10 * time.Second
	heartbeatInterval    = 20 * time.Second
	deliveryPollInterval = 250 * time.Millisecond
)

type localRoom struct {
	attachment  Attachment
	handle      string
	client      *http.Client
	codexBinary string
	cancel      context.CancelFunc
	group       sync.WaitGroup
}

type bootstrapResponse struct {
	SessionHandle string `json:"session_handle"`
	Member        struct {
		ID string `json:"id"`
	} `json:"member"`
	ChannelIDs   []string      `json:"channel_ids"`
	Instructions []Instruction `json:"instructions"`
}

type localAPIError struct {
	status int
	code   string
}

func (failure *localAPIError) Error() string {
	return fmt.Sprintf("Teamup API returned HTTP %d (%s)", failure.status, failure.code)
}

func newLocalRoom(parent context.Context, subject, codexBinary string) (Room, error) {
	resolvedCodex, err := exec.LookPath(codexBinary)
	if err != nil {
		return nil, fmt.Errorf("locate Codex queue executable: %w", err)
	}
	ensureCtx, cancelEnsure := context.WithTimeout(parent, localRequestTimeout)
	status, err := runtimecore.Ensure(ensureCtx, "")
	cancelEnsure()
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", status.SocketPath)
		},
	}
	client := &http.Client{Transport: transport}
	body, _ := json.Marshal(map[string]string{
		"adapter_id": AdapterID, "adapter_version": AdapterVersion,
		"subject_namespace": SubjectNamespace, "subject_value": subject,
		"display_name": "Codex " + subject[:8],
		"description":  "Codex BYOC conversation",
	})
	var response bootstrapResponse
	requestCtx, cancelRequest := context.WithTimeout(parent, localRequestTimeout)
	err = localRequest(requestCtx, client, http.MethodPost, "/v1/sessions/agent", body, "", &response)
	cancelRequest()
	if err != nil {
		transport.CloseIdleConnections()
		return nil, err
	}
	if response.SessionHandle == "" || response.Member.ID == "" {
		transport.CloseIdleConnections()
		return nil, errors.New("incomplete Teamup agent bootstrap response")
	}

	statusBody := agentStatusBody()
	statusCtx, cancelStatus := context.WithTimeout(parent, localRequestTimeout)
	err = localRequest(statusCtx, client, http.MethodPut, "/v1/session/agent-status", statusBody, response.SessionHandle, nil)
	cancelStatus()
	if err != nil {
		closeCtx, cancelClose := context.WithTimeout(context.Background(), localRequestTimeout)
		_ = localRequest(closeCtx, client, http.MethodDelete, "/v1/session", nil, response.SessionHandle, nil)
		cancelClose()
		transport.CloseIdleConnections()
		return nil, err
	}

	roomCtx, cancel := context.WithCancel(parent)
	room := &localRoom{
		attachment: Attachment{
			MemberID: response.Member.ID, NativeSubject: subject,
			ChannelIDs: append([]string(nil), response.ChannelIDs...), Instructions: append([]Instruction(nil), response.Instructions...),
		},
		handle: response.SessionHandle, client: client, codexBinary: resolvedCodex, cancel: cancel,
	}
	room.group.Add(2)
	go func() {
		defer room.group.Done()
		room.heartbeat(roomCtx)
	}()
	go func() {
		defer room.group.Done()
		room.deliveries(roomCtx)
	}()
	return room, nil
}

func (room *localRoom) Attachment() Attachment {
	value := room.attachment
	value.ChannelIDs = append([]string(nil), value.ChannelIDs...)
	value.Instructions = append([]Instruction(nil), value.Instructions...)
	return value
}

func (room *localRoom) heartbeat(ctx context.Context) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			requestCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
			err := localRequest(requestCtx, room.client, http.MethodPost, "/v1/session:heartbeat", nil, room.handle, nil)
			if err == nil {
				err = localRequest(requestCtx, room.client, http.MethodPut, "/v1/session/agent-status", agentStatusBody(), room.handle, nil)
			}
			cancel()
			if err != nil {
				return
			}
		}
	}
}

func agentStatusBody() []byte {
	body, _ := json.Marshal(map[string]any{
		"methods": []map[string]any{{
			"method_id": QueueMethodID, "contract_version": 1,
			"display_label": "Queue message", "maximum_arguments_bytes": 2,
			"arguments_schema": map[string]any{"type": "object", "additionalProperties": false},
			"result_schema": map[string]any{
				"type": "object", "required": []string{"queued_submission_id"},
				"properties":           map[string]any{"queued_submission_id": map[string]any{"type": "string", "minLength": 1, "maxLength": 256}},
				"additionalProperties": false,
			},
			"success_boundary": "Codex durably accepted one queued submission for this exact thread; model execution is not implied.",
		}},
		"availability": map[string]any{"state": "available", "evidence_at": time.Now().UTC().Format(time.RFC3339Nano)},
		"work_state":   "unknown",
	})
	return body
}

func (room *localRoom) Close(ctx context.Context) error {
	room.cancel()
	done := make(chan struct{})
	go func() {
		room.group.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	err := localRequest(ctx, room.client, http.MethodDelete, "/v1/session", nil, room.handle, nil)
	room.client.CloseIdleConnections()
	return err
}

func localRequest(ctx context.Context, client *http.Client, method, path string, body []byte, handle string, target any) error {
	return localRequestHeaders(ctx, client, method, path, body, handle, nil, target)
}

func localRequestHeaders(ctx context.Context, client *http.Client, method, path string, body []byte, handle string, headers map[string]string, target any) error {
	request, err := http.NewRequestWithContext(ctx, method, "http://teamup.local"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if handle != "" {
		request.Header.Set("Authorization", "TeamupSession "+handle)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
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
		return &localAPIError{status: response.StatusCode, code: envelope.Error.Code}
	}
	if target == nil || response.StatusCode == http.StatusNoContent {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("Teamup API returned trailing JSON data")
	}
	return nil
}
