package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/chat"
)

func TestDiscordDeleteGuardSocketAndGeneration(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("private bridge deletion control is Linux-only")
	}
	fixture := newProjectRepositoryFixture(t)
	now := fixture.now.UnixMicro()
	if _, err := fixture.store.DB().Exec(`INSERT INTO plugin_enablements(
plugin_id, component_kind, service_id, enabled, approved_registration_path,
approved_registration_revision, revision, created_at_us, updated_at_us)
VALUES(?, 'service', ?, 1, '/fixture/discord-bridge.json', 1, 1, ?, ?)`,
		discordBridgePluginID, testServiceID, now, now); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("@teamup-discord-delete-v1-u%d-host-test-%d", os.Geteuid(), time.Now().UnixNano())
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	seen := make(chan string, 4)
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			var request bridgeDeleteRequest
			_ = json.NewDecoder(connection).Decode(&request)
			seen <- request.Action
			response := bridgeDeleteResponse{}
			if request.Action == "prepare" {
				response = bridgeDeleteResponse{GuardID: "fixture-guard", DurableCursor: 7, MessageWatermark: 7}
			} else if request.Action == "validate" {
				response.GuardID = request.GuardID
			}
			_ = json.NewEncoder(connection).Encode(response)
			_ = connection.Close()
		}
	}()
	host := &Host{repository: fixture.repository, processes: make(map[string]*ownedProcess)}
	process := &ownedProcess{pluginID: discordBridgePluginID, serviceID: testServiceID,
		state: RuntimeRunning, controlSocketPath: path}
	host.processes[discordBridgePluginID] = process
	guard, err := host.PrepareChannelDelete(context.Background(), "chn_00000000000000000000000000", 7, nil)
	if err != nil || guard == nil {
		t.Fatalf("prepare = %T, %v", guard, err)
	}
	if err := guard.Validate(context.Background()); err != nil {
		t.Fatalf("validate = %v", err)
	}
	host.mu.Lock()
	host.processes[discordBridgePluginID] = &ownedProcess{state: RuntimeRunning}
	host.mu.Unlock()
	if err := guard.Validate(context.Background()); !errors.Is(err, chat.ErrChannelBusy) {
		t.Fatalf("stale generation validated: %v", err)
	}
	host.mu.Lock()
	host.processes[discordBridgePluginID] = process
	host.mu.Unlock()
	if err := guard.Commit(context.Background()); err != nil {
		t.Fatalf("commit = %v", err)
	}
	guard.Release()
	for _, want := range []string{"prepare", "validate", "commit", "release_after_commit"} {
		select {
		case got := <-seen:
			if got != want {
				t.Fatalf("socket action = %q, want %q", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing socket action %q", want)
		}
	}
}
