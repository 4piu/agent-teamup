//go:build linux

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/claude"
	"github.com/4piu/agent-teamup/internal/httpapi"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestManagedClaudeConnectorDeliveryBlackBox(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping managed Claude connector process fixture in short mode")
	}
	harness := newRuntimeHarness(t)
	projectPath := harness.newProject(t, "claude-managed-connector")
	harness.deferDown(t, projectPath)
	permission := httpapi.AgentAdapterPermission{
		AdapterID: claude.AdapterID, AdapterVersion: claude.AdapterVersion, SubjectNamespace: claude.SubjectNamespace,
	}
	if _, err := runtimecore.ConfigureAgentAdapter(context.Background(), projectPath, permission, true); err != nil {
		t.Fatal(err)
	}

	const (
		sessionID = "123e4567-e89b-12d3-a456-426614174000"
		bindingID = "bnd_0123456789abcdef0123456789abcdef"
	)
	driver := newClaudeDriverFixture(t)
	command := harness.command(projectPath, nil, "connector", "claude", "mcp",
		"--session-id", sessionID, "--binding-id", bindingID, "--driver-socket", driver.path)
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-managed-blackbox", Version: "1"}, nil)
	connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
	session, err := client.Connect(connectCtx, &mcp.CommandTransport{Command: command}, nil)
	cancelConnect()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	attached, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "attach", Arguments: map[string]any{"native_subject": sessionID},
	})
	if err != nil || attached.IsError {
		t.Fatalf("attach = %+v, %v", attached, err)
	}
	status, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{}})
	statusJSON, _ := json.Marshal(status.StructuredContent)
	if err != nil || status.IsError || !strings.Contains(string(statusJSON), `"delivery_method":"claude/queue-message"`) {
		t.Fatalf("status = %s, %v", statusJSON, err)
	}

	membersOutput := harness.mustRun(t, projectPath, "chat", "members", "--json")
	var members struct {
		Members []struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"members"`
	}
	if err = json.Unmarshal([]byte(membersOutput), &members); err != nil {
		t.Fatal(err)
	}
	memberID := ""
	for _, member := range members.Members {
		if member.DisplayName == "Claude "+sessionID[:8] {
			memberID = member.ID
		}
	}
	if memberID == "" {
		t.Fatalf("Claude member not found: %s", membersOutput)
	}
	channelsOutput := harness.mustRun(t, projectPath, "chat", "channels", "--json")
	var channels struct {
		Channels []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"channels"`
	}
	if err = json.Unmarshal([]byte(channelsOutput), &channels); err != nil {
		t.Fatal(err)
	}
	channelID := ""
	for _, channel := range channels.Channels {
		if channel.Name == "global" {
			channelID = channel.ID
		}
	}
	if channelID == "" {
		t.Fatalf("global channel not found: %s", channelsOutput)
	}

	harness.mustRun(t, projectPath, "chat", "send", "--channel", channelID, "--to", memberID,
		"--text", "Perform the managed Claude fixture task.", "--delivery-method", claude.QueueMethodID,
		"--contract-version", "1", "--delivery-arguments", "{}", "--json")
	select {
	case request := <-driver.requests:
		if request.BindingID != bindingID || request.NativeSessionID != sessionID || request.DeliveryID == "" ||
			request.CommandUUID == "" || !strings.Contains(request.Text, "Perform the managed Claude fixture task.") {
			t.Fatalf("driver request = %+v", request)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("connector did not invoke private Claude driver")
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		deliveries := harness.mustRun(t, projectPath, "chat", "deliveries", "--recipient", memberID, "--state", "succeeded", "--json")
		var envelope struct {
			Deliveries []json.RawMessage `json:"deliveries"`
		}
		if err = json.Unmarshal([]byte(deliveries), &envelope); err != nil {
			t.Fatal(err)
		}
		if len(envelope.Deliveries) == 1 {
			if !strings.Contains(string(envelope.Deliveries[0]), "queued_command_uuid") || !strings.Contains(string(envelope.Deliveries[0]), sessionID) {
				t.Fatalf("delivery result omitted native receipt: %s", envelope.Deliveries[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Claude delivery did not succeed: %s", deliveries)
		}
		time.Sleep(25 * time.Millisecond)
	}

	harness.mustRun(t, projectPath, "server", "down", "--force")
	reconnectDeadline := time.Now().Add(5 * time.Second)
	for {
		snapshot, snapshotErr := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "room_snapshot", Arguments: map[string]any{}})
		if snapshotErr == nil && snapshot != nil && !snapshot.IsError {
			break
		}
		if time.Now().After(reconnectDeadline) {
			t.Fatalf("managed Claude connector did not recover after server restart: err=%v result=%+v", snapshotErr, snapshot)
		}
		time.Sleep(100 * time.Millisecond)
	}
	membersAfterRestart := harness.mustRun(t, projectPath, "chat", "members", "--json")
	if !strings.Contains(membersAfterRestart, memberID) || strings.Count(membersAfterRestart, "Claude "+sessionID[:8]) != 1 {
		t.Fatalf("same Claude session did not recover as one stable member: %s", membersAfterRestart)
	}
}

type claudeDriverRequest struct {
	Version         int    `json:"version"`
	BindingID       string `json:"binding_id"`
	NativeSessionID string `json:"native_session_id"`
	DeliveryID      string `json:"delivery_id"`
	CommandUUID     string `json:"command_uuid"`
	Text            string `json:"text"`
}

type claudeDriverFixture struct {
	path     string
	listener *net.UnixListener
	requests chan claudeDriverRequest
	done     chan struct{}
	once     sync.Once
}

func newClaudeDriverFixture(t *testing.T) *claudeDriverFixture {
	t.Helper()
	directory, err := os.MkdirTemp("", "tu-claude-driver.")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "driver.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(true)
	if err = os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := &claudeDriverFixture{path: path, listener: listener, requests: make(chan claudeDriverRequest, 8), done: make(chan struct{})}
	go fixture.serve()
	t.Cleanup(func() {
		fixture.close()
		_ = os.RemoveAll(directory)
	})
	return fixture
}

func (fixture *claudeDriverFixture) serve() {
	defer close(fixture.done)
	for {
		connection, err := fixture.listener.AcceptUnix()
		if err != nil {
			return
		}
		var request claudeDriverRequest
		err = json.NewDecoder(bufio.NewReader(connection)).Decode(&request)
		if err == nil {
			fixture.requests <- request
			response := map[string]any{
				"version": request.Version, "delivery_id": request.DeliveryID, "command_uuid": request.CommandUUID,
				"native_session_id": request.NativeSessionID, "outcome": "succeeded", "receipt_state": "queued",
			}
			_ = json.NewEncoder(connection).Encode(response)
		}
		_ = connection.Close()
	}
}

func (fixture *claudeDriverFixture) close() {
	fixture.once.Do(func() {
		_ = fixture.listener.Close()
		<-fixture.done
	})
}
