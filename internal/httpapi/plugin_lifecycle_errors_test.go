package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
)

func TestPluginLifecycleErrorsMapToTheirOwnCodes(t *testing.T) {
	busy := mapPluginError(&plugins.BusyError{Transition: "restart"})
	if busy.Status != http.StatusConflict || busy.Code != "busy" || busy.Details["transition"] != "restart" {
		t.Fatalf("busy = %#v", busy)
	}
	unconfirmed := mapPluginError(errors.Join(plugins.ErrStopUnconfirmed, errors.New("plugin process did not exit after termination")))
	if unconfirmed.Status != http.StatusConflict || unconfirmed.Code != "stop_unconfirmed" {
		t.Fatalf("stop unconfirmed = %#v", unconfirmed)
	}
	changed := mapPluginError(fmt.Errorf("%w: %w", plugins.ErrLaunchValidation, plugins.ErrSelectionChanged))
	if changed.Status != http.StatusConflict || changed.Code != "plugin_unavailable" || changed.Details["step"] != "validate" {
		t.Fatalf("changed bundle = %#v", changed)
	}
	incompatible := mapPluginError(fmt.Errorf("%w: %w", plugins.ErrLaunchValidation, plugins.ErrEnablementComponentConflict))
	if incompatible.Status != http.StatusConflict || incompatible.Code != "plugin_incompatible" || incompatible.Details["step"] != "validate" {
		t.Fatalf("incompatible bundle = %#v", incompatible)
	}
}
