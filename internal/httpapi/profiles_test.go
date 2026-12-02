package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestDiagnosticsProfileGating(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, f, true)
	agent, _ := bootstrapTestAgent(t, f, "profiler-agent")
	service, _ := installHTTPBridgeFixture(t, f)

	check := func(t *testing.T, path, handle string, wantStatus int, wantCode string) {
		t.Helper()
		response := f.request(http.MethodGet, "/v1/diagnostics/profiles/"+path, "", handle, nil)
		var result struct {
			Error struct{ Code, Message string }
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil ||
			response.Code != wantStatus || result.Error.Code != wantCode {
			t.Fatalf("profile %s: got %d %s, want %d %s", path, response.Code, response.Body.String(), wantStatus, wantCode)
		}
		if wantCode == "profiling_off" && result.Error.Message != "Profiling is off. Restart the server with TEAMUP_PROFILING=1: teamup server down, then TEAMUP_PROFILING=1 teamup server up -d." {
			t.Fatalf("unexpected restart hint: %q", result.Error.Message)
		}
	}

	t.Run("off", func(t *testing.T) {
		check(t, "heap", operator, http.StatusConflict, "profiling_off")
	})
	t.Run("agent", func(t *testing.T) {
		check(t, "heap", agent, http.StatusForbidden, "forbidden")
	})
	t.Run("service", func(t *testing.T) {
		check(t, "heap", service, http.StatusForbidden, "forbidden")
	})

	f.server.profiling = true
	for _, path := range []string{"threads", "heap?seconds=1", "cpu?seconds=", "cpu?seconds=0", "cpu?seconds=121", "cpu?seconds=1.5", "cpu?seconds=1&seconds=2"} {
		t.Run(path, func(t *testing.T) {
			check(t, path, operator, http.StatusBadRequest, "invalid_request")
		})
	}
}
