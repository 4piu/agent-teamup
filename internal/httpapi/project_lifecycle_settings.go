package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/4piu/agent-teamup/internal/chat"
	"github.com/4piu/agent-teamup/internal/session"
)

var (
	ErrConfigUnavailable = errors.New("project config unavailable")
	ErrLifecycleBusy     = errors.New("project lifecycle busy")
)

type LifecycleSettingState struct {
	State  string          `json:"state"`
	Value  string          `json:"value,omitempty"`
	Source string          `json:"source,omitempty"`
	Stored json.RawMessage `json:"stored,omitempty"`
}

type LifecycleSettings interface {
	Get(context.Context) (LifecycleSettingState, error)
	CompareAndSet(context.Context, json.RawMessage, string) (LifecycleSettingState, error)
}

type lifecycleSettingPut struct {
	Value         string          `json:"value"`
	ExpectedValue json.RawMessage `json:"expected_value"`
}

func (server *Server) getAgentsAfterServerRestart(w http.ResponseWriter, r *http.Request, snapshot session.Session, _ chat.Actor) {
	if !requirePluginOperator(w, snapshot) {
		return
	}
	if err := requireEmptyBody(r); err != nil {
		writeError(w, invalidRequest(err))
		return
	}
	if server.lifecycleSettings == nil {
		writeError(w, apiError{Status: 503, Code: "config_unavailable", Message: "project config is unavailable"})
		return
	}
	state, err := server.lifecycleSettings.Get(r.Context())
	if err != nil {
		writeLifecycleSettingError(w, err)
		return
	}
	if state.State == "invalid" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{"code": "setting_invalid"}, "stored": state.Stored})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"value": state.Value, "source": state.Source, "applies_from": "next_server_stop"})
}

func (server *Server) putAgentsAfterServerRestart(w http.ResponseWriter, r *http.Request, snapshot session.Session, _ chat.Actor) {
	if !requirePluginOperator(w, snapshot) {
		return
	}
	var body lifecycleSettingPut
	if err := decodeStrict(r, &body); err != nil || body.ExpectedValue == nil || !validRestartValue(body.Value) {
		writeError(w, invalidRequest(errors.New("value and expected_value are required")))
		return
	}
	if server.lifecycleSettings == nil {
		writeLifecycleSettingError(w, ErrConfigUnavailable)
		return
	}
	state, err := server.lifecycleSettings.CompareAndSet(r.Context(), body.ExpectedValue, body.Value)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if changed := (*SettingChangedError)(nil); errors.As(err, &changed) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{"code": "setting_changed"}, "current": changed.Current})
			return
		}
		writeLifecycleSettingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"value": state.Value, "source": state.Source, "applies_from": "next_server_stop"})
}

type SettingChangedError struct{ Current LifecycleSettingState }

func (e *SettingChangedError) Error() string { return "lifecycle setting changed" }
func validRestartValue(v string) bool        { return v == "off" || v == "last_state" || v == "on" }
func writeLifecycleSettingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrConfigUnavailable):
		writeError(w, apiError{Status: 503, Code: "config_unavailable", Message: "project config is unavailable"})
	case errors.Is(err, ErrLifecycleBusy), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeError(w, apiError{Status: 503, Code: "lifecycle_busy", Message: "project lifecycle is busy"})
	default:
		writeError(w, apiError{Status: 500, Code: "internal_error", Message: "lifecycle setting failed"})
	}
}
