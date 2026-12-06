package roomtest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// Server publishes a real test-owned local endpoint and process/nonce-verified
// descriptor. Adapters exercise the public room constructor without exporting
// core session handles, private locks or a production discovery override.
type Server struct {
	ProjectRoot string
	ProjectID   string
}

// NewServer wraps the handler with the health identity expected by Probe and
// Ensure. All state lives under t.TempDir; no server process or model is run.
func NewServer(t *testing.T, handler http.Handler) *Server {
	t.Helper()
	root := t.TempDir()
	project, err := runtimecore.Init(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := localruntime.ResolvePaths(root, project.Binding.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := localruntime.NewDescriptor(paths.ProjectRoot, project.Binding.ProjectID, paths.SocketPath, localruntime.StateReady)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := listenEndpoint(project.Binding.ProjectID, paths.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"project_root": descriptor.ProjectRoot, "project_root_device": descriptor.ProjectRootDevice, "project_root_inode": descriptor.ProjectRootInode,
				"protocol_version": descriptor.ProtocolVersion,
				"project_id":       descriptor.ProjectID, "instance_nonce": descriptor.InstanceNonce,
				"state": "ready", "manual_hold": false,
				"phase": "active", "last_use_at": nil, "idle_deadline_at": nil,
			})
			return
		}
		handler.ServeHTTP(w, r)
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		Await(t, done, "fixture local server")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lock, err := localruntime.AcquireLifecycleLock(ctx, paths.LifecycleLock)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	publisher, err := localruntime.NewActivator(paths, lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Publish(descriptor); err != nil {
		t.Fatal(err)
	}
	return &Server{ProjectRoot: root, ProjectID: descriptor.ProjectID}
}

// NewWireServer bridges the in-memory contract fixture to the real local
// transport. An otherwise empty successful event stream stays open until the
// client closes, avoiding artificial reconnects unrelated to the test.
func NewWireServer(t *testing.T, wire *Wire, role string) *Server {
	t.Helper()
	client := wire.Client(role)
	server := NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, err := client.Transport.RoundTrip(r)
		if err != nil {
			// A failed transport closes the connection, rather than inventing
			// an application error with different retry semantics.
			panic(http.ErrAbortHandler)
		}
		defer response.Body.Close()
		stream := r.URL.Path == "/v1/events" && response.StatusCode == http.StatusOK
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		for name, values := range response.Header {
			w.Header()[name] = values
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
		if stream {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	wire.mu.Lock()
	wire.fixtureRoomID = server.ProjectID
	wire.mu.Unlock()
	t.Cleanup(wire.ReleaseAll)
	return server
}
