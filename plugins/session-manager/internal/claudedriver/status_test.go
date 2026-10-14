package claudedriver

import (
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/claude"
)

// Room status for a managed Claude worker reads its own controller's
// activity through the driver, with the exact binding and session only.
func TestStatusReportsTheControllerActivityWithoutSubmitting(t *testing.T) {
	control := &fakeController{activity: claude.ActivityBusy}
	server := listenTestServer(t, newTestDriver(t, control))
	request := Request{Version: ProtocolVersion, Method: MethodStatus, BindingID: testBinding, NativeSessionID: testSession}
	before := time.Now().UTC()
	response := roundTrip(t, server.Path(), request)
	observed, err := time.Parse(time.RFC3339Nano, response.ObservedAt)
	if response.Outcome != "succeeded" || response.Status != claude.ActivityBusy || response.NativeSessionID != testSession || err != nil || observed.Before(before) || response.ManagedContext != nil {
		t.Fatalf("status: %+v err=%v", response, err)
	}
	control.mu.Lock()
	control.activity = claude.ActivityIdle
	control.mu.Unlock()
	if response = roundTrip(t, server.Path(), request); response.Status != claude.ActivityIdle {
		t.Fatalf("status after the turn: %+v", response)
	}
	for _, mutate := range []func(*Request){
		func(r *Request) { r.BindingID = "bnd_00000000000000000000000000000000" },
		func(r *Request) { r.NativeSessionID = "223e4567-e89b-12d3-a456-426614174000" },
		func(r *Request) { r.Version = ProtocolVersion + 1 },
		func(r *Request) { r.Text = "not a status query" },
		func(r *Request) { r.InputID = "inp_00000000000000000000000000" },
		func(r *Request) { r.CommandUUID = "323e4567-e89b-12d3-a456-426614174000" },
	} {
		wrong := request
		mutate(&wrong)
		if response := roundTrip(t, server.Path(), wrong); response.Outcome != "failed" || response.Status != "" || response.ObservedAt != "" {
			t.Fatalf("mismatched status request answered: %+v", response)
		}
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.calls != 0 {
		t.Fatal("reading status submitted native input")
	}
}
