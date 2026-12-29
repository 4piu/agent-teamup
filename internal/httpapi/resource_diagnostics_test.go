package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/resources"
	"github.com/4piu/agent-teamup/internal/session"
)

func TestResourceDiagnosticsOperatorAndConcurrentSample(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, f, true)
	agent, _ := bootstrapTestAgent(t, f, "resource-reader")
	const path = "/v1/diagnostics/resources"
	refused := f.request(http.MethodGet, path, "", agent, nil)
	if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "\"forbidden\"") {
		t.Fatal(refused.Code, refused.Body.String())
	}
	const readers = 5
	var responses [readers]resources.Diagnostics
	var body []byte
	var wait sync.WaitGroup
	start := make(chan struct{})
	for i := range responses {
		wait.Go(func() {
			<-start
			response := f.request(http.MethodGet, path, "", operator, nil)
			if response.Code != http.StatusOK {
				t.Errorf("resources %d: %d %s", i, response.Code, response.Body.String())
				return
			}
			if err := json.Unmarshal(response.Body.Bytes(), &responses[i]); err != nil {
				t.Error(err)
			}
			if i == 0 {
				body = response.Body.Bytes()
			}
		})
	}
	close(start)
	wait.Wait()
	assertContractSchema(t, "/components/schemas/ResourceDiagnostics", body)
	for _, response := range responses {
		if response.SampleMS != 1000 || response.MeasuredAt.IsZero() || response.MeasuredAt != responses[0].MeasuredAt || len(response.Groups) != 1 {
			t.Fatalf("expected the same sample for each request: %+v", response)
		}
		room := response.Groups[0]
		if room.Kind != "room" || room.State != "measured" || room.Processes == nil || *room.Processes != 1 || room.MemoryBytes == nil || *room.MemoryBytes == 0 || room.CPUPercent == nil {
			t.Fatalf("room sample: %+v", room)
		}
	}
	next := f.request(http.MethodGet, path, "", operator, nil)
	var fresh resources.Diagnostics
	if next.Code != http.StatusOK {
		t.Fatal(next.Code, next.Body.String())
	}
	if err := json.Unmarshal(next.Body.Bytes(), &fresh); err != nil {
		t.Fatal(err)
	}
	if !fresh.MeasuredAt.After(responses[0].MeasuredAt) {
		t.Fatal("a later request reused the completed sample")
	}

}

func TestResourcesTrackOnlyAuthenticatedMatchingPeer(t *testing.T) {
	identity, err := localruntime.IdentifyProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	server := Server{webUIProcessID: func() int { return identity.PID }}
	request := func(peer localruntime.ProcessIdentity) *http.Request {
		req, _ := http.NewRequest(http.MethodGet, "/v1/project", nil)
		return req.WithContext(context.WithValue(req.Context(), peerProcessKey{}, peer))
	}
	wrong := identity
	wrong.Started++
	server.observeOperatorPeer(request(wrong), session.Session{Role: session.RoleOperator})
	server.observeOperatorPeer(request(identity), session.Session{})
	if server.resourceState.webUI.PID != 0 {
		t.Fatal("unverified peer was associated with the Web UI")
	}
	server.observeOperatorPeer(request(identity), session.Session{Role: session.RoleOperator})
	if server.resourceState.webUI != identity {
		t.Fatal("authenticated Web UI peer was not recorded")
	}
}

type unreadableResourcePlugins struct{ PluginAdministration }

func (unreadableResourcePlugins) Statuses(context.Context) ([]plugins.PluginStatus, error) {
	return nil, errors.New("private plugin lookup error")
}

func TestResourceDiagnosticsUnreadableGroupList(t *testing.T) {
	for _, name := range []string{"plugin status", "worker roster"} {
		t.Run(name, func(t *testing.T) {
			f := newAPIFixture(t, nil)
			if name == "plugin status" {
				f.server.pluginAdministration = unreadableResourcePlugins{}
			} else if err := f.store.Close(); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodGet, "/v1/diagnostics/resources", nil)
			recorder := httptest.NewRecorder()
			f.server.resourceDiagnostics(recorder, request, session.Session{Role: session.RoleOperator}, chat.Actor{})
			body := recorder.Body.String()
			if recorder.Code != http.StatusInternalServerError || !strings.Contains(body, `"code":"internal_error"`) ||
				!strings.Contains(body, "an internal server error occurred") || strings.Contains(body, "private plugin lookup error") {
				t.Fatalf("unreadable group list: %d %s", recorder.Code, body)
			}
		})
	}
}
