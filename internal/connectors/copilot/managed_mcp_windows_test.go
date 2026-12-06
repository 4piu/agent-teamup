package copilot

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/parentexit"
	"github.com/4piu/agent-teamup/internal/settings"
)

func listenManagedMCPTestLink(t *testing.T) (string, net.Listener) {
	t.Helper()
	id, err := identity.Generate("prj")
	if err != nil {
		t.Fatal(err)
	}
	room, err := localruntime.Endpoint(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	path, err := localruntime.ManagedLinkPipeName(room)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := localruntime.ListenUserPipe(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return path, listener
}

func TestWindowsManagedMCPEndsOnParentEOF(t *testing.T) {
	const childLink = "TEAMUP_TEST_COPILOT_PARENT_EOF_LINK"
	const childRoot = "TEAMUP_TEST_COPILOT_PARENT_EOF_ROOT"
	const member = "mem_00000000000000000000000000"
	if path := os.Getenv(childLink); path != "" {
		launch := managedlink.Launch{
			Socket: path, Member: member, Nonce: strings.Repeat("b", 64),
			Namespace: "copilot", Subject: "12345678-1234-1234-1234-123456789abc",
		}
		root := os.Getenv(childRoot)
		err := RunManagedMCP(context.Background(), io.Discard, launch, strings.Repeat("a", 64), root)
		if !errors.Is(err, context.Canceled) && (root == "" || err != nil) {
			t.Fatalf("managed MCP after EOF: %v", err)
		}
		return
	}

	for _, scenario := range []string{"awaiting_welcome", "attached_delete_answers", "attached_delete_stalls"} {
		t.Run(scenario, func(t *testing.T) {
			var root string
			var ready <-chan error
			var deleting <-chan struct{}
			if scenario != "awaiting_welcome" {
				root, ready, deleting = managedMCPRoomFixture(t, member, scenario == "attached_delete_stalls")
			}
			path, listener := listenManagedMCPTestLink(t)
			hello := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					hello <- err
					return
				}
				defer conn.Close()
				_ = conn.SetReadDeadline(time.Now().Add(8 * time.Second))
				reader := bufio.NewReader(conn)
				_, err = reader.ReadString('\n')
				hello <- err
				if err != nil {
					return
				}
				if root != "" {
					_, _ = io.WriteString(conn, `{"type":"welcome","protocol":1}`+"\n")
				}
				_, _ = io.Copy(io.Discard, reader)
			}()
			if ready == nil {
				ready = hello
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWindowsManagedMCPEndsOnParentEOF$")
			cmd.Env = append(os.Environ(), childLink+"="+path, childRoot+"="+root)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			lifetime, err := parentexit.Attach(cmd)
			if err != nil {
				t.Fatal(err)
			}
			defer lifetime.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			lifetime.Started()
			done := make(chan struct{})
			var waitErr error
			var exited time.Time
			go func() {
				waitErr = cmd.Wait()
				exited = time.Now()
				close(done)
			}()
			defer func() { _ = cmd.Process.Kill(); <-done }()

			select {
			case err := <-ready:
				if err != nil {
					t.Fatal(err)
				}
			case <-done:
				t.Fatalf("managed MCP exited before EOF: %v", waitErr)
			case <-time.After(8 * time.Second):
				t.Fatal("managed MCP did not reach the expected startup stage")
			}

			start := time.Now()
			lifetime.Close()
			timer := time.NewTimer(time.Until(start.Add(2 * time.Second)))
			defer timer.Stop()
			select {
			case <-done:
				if waitErr != nil {
					t.Fatal(waitErr)
				}
				elapsed := exited.Sub(start)
				if elapsed > 2*time.Second {
					t.Fatalf("managed MCP exited %s after parent EOF, want within 2 s", elapsed)
				}
				t.Logf("managed MCP exited %s after parent EOF", elapsed)
			case <-timer.C:
				t.Fatal("managed MCP did not exit within 2 s of parent EOF")
			}
			if deleting != nil {
				select {
				case <-deleting:
				default:
					t.Fatal("managed MCP did not attempt DELETE /v1/session")
				}
			}
		})
	}
}

func managedMCPRoomFixture(t *testing.T, member string, stallDelete bool) (string, <-chan error, <-chan struct{}) {
	t.Helper()
	t.Setenv("LOCALAPPDATA", t.TempDir())
	ready := make(chan error, 1)
	deleting := make(chan struct{}, 1)
	release := make(chan struct{})
	cfg, err := settings.NewSnapshot(settings.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	var roomID string
	room := roomtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/agent":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"room_instructions": connectorchat.RoomInstructions{RoomID: roomID},
				"session_handle":    "fixture-handle",
				"session":           map[string]any{"id": "ses_fixture"},
				"member":            map[string]any{"id": member, "authority_epoch": 1},
				"settings":          cfg,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/snapshot":
			_ = json.NewEncoder(w).Encode(map[string]any{"room_instructions": connectorchat.RoomInstructions{RoomID: roomID}, "through_sequence": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			select {
			case ready <- nil:
			default:
			}
			<-r.Context().Done()
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/session":
			deleting <- struct{}{}
			if stallDelete {
				<-release
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = io.WriteString(w, "{}")
		}
	}))
	t.Cleanup(func() { close(release) })
	roomID = room.ProjectID
	return room.ProjectRoot, ready, deleting
}
