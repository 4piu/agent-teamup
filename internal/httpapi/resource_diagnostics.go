package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"sync"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/resources"
	"github.com/4piu/agent-teamup/internal/session"
)

const webUIPluginID = "teamup.webui"

type peerProcessKey struct{}

// WithPeerProcess captures identity from the verified project socket at accept.
func WithPeerProcess(ctx context.Context, connection net.Conn) context.Context {
	peer := localruntime.AcceptedPeerProcess(connection)
	if peer.PID == 0 {
		return ctx
	}
	return context.WithValue(ctx, peerProcessKey{}, peer)
}

type resourceState struct {
	sampler resources.Sampler
	mu      sync.Mutex
	webUI   localruntime.ProcessIdentity
}

func (server *Server) observeOperatorPeer(request *http.Request, snapshot session.Session) {
	if snapshot.Role != session.RoleOperator || server.webUIProcessID == nil {
		return
	}
	peer, ok := request.Context().Value(peerProcessKey{}).(localruntime.ProcessIdentity)
	if !ok {
		return
	}
	state := &server.resourceState
	state.mu.Lock()
	defer state.mu.Unlock()
	if peer == state.webUI {
		return
	}
	if peer.PID == server.webUIProcessID() {
		if current, err := localruntime.IdentifyProcess(peer.PID); err == nil && peer == current {
			state.webUI = peer
		}
	}
}

func (server *Server) resourceTargets(ctx context.Context) ([]resources.Target, error) {
	targets := []resources.Target{{Kind: "room", Process: localruntime.ProcessIdentity{PID: os.Getpid()}}}
	statuses, err := server.pluginStatuses(ctx)
	if err != nil {
		return nil, err
	}
	processes, _ := server.pluginAdministration.(interface {
		ResourceProcess(string) localruntime.ProcessIdentity
	})
	for _, status := range statuses {
		target := resources.Target{Kind: "plugin", PluginID: status.PluginID}
		switch {
		case status.PluginID == webUIPluginID && status.ComponentKind == plugins.ComponentClient:
			server.resourceState.mu.Lock()
			target.Process = server.resourceState.webUI
			server.resourceState.mu.Unlock()
		case status.ComponentKind == plugins.ComponentService && processes != nil:
			target.Process = processes.ResourceProcess(status.PluginID)
		}
		targets = append(targets, target)
	}
	workers, err := server.repository.ManagedProcesses(ctx)
	if err != nil {
		return nil, err
	}
	for _, worker := range workers {
		targets = append(targets, resources.Target{Kind: "worker", MemberID: worker.MemberID, Process: worker.Process})
	}
	return targets, nil
}

func (server *Server) resourceDiagnostics(writer http.ResponseWriter, request *http.Request, snapshot session.Session, _ chat.Actor) {
	if snapshot.Role != session.RoleOperator {
		writeError(writer, apiError{Status: http.StatusForbidden, Code: "forbidden", Message: "operation is not authorized"})
		return
	}
	result, err := server.resourceState.sampler.Read(request.Context(), server.resourceTargets)
	if err != nil {
		var tableErr *resources.ProcessTableError
		if errors.As(err, &tableErr) {
			writeError(writer, apiError{Status: http.StatusInternalServerError, Code: "resources_unavailable", Message: "Couldn't measure processes: " + tableErr.Error() + "."})
		} else {
			writeError(writer, apiError{Status: http.StatusInternalServerError, Code: "internal_error", Message: "an internal server error occurred"})
		}
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writeJSON(writer, http.StatusOK, result)
}
