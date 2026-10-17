package claude

import (
	"context"
	"errors"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	runtimecore "github.com/4piu/agent-teamup/internal/runtime"
)

// A managed worker's startup attachment only finds a running server.
func TestManagedStartupIsPassive(t *testing.T) {
	var probes, ensures int
	restore := localroom.ReplaceDiscoveryForTest(
		func(context.Context, string) (runtimecore.Status, error) {
			probes++
			return runtimecore.Status{}, runtimecore.ErrNotRunning
		},
		func(context.Context, string) (runtimecore.Status, error) {
			ensures++
			return runtimecore.Status{}, errors.New("ensure refused in test")
		})
	t.Cleanup(restore)
	managed := connectorchat.ManagedContext{SessionHandle: "private-service-handle", SubjectNamespace: "claude", SubjectValue: testSessionID,
		Owner: connectorchat.ManagedControlOwner{ControlMode: "managed", ServiceID: "session-manager", EnablementRevision: 1, BindingID: testBindingID, AcquisitionID: "one-acquisition", Revision: 1, EffectAuthority: connectorchat.EffectAuthority{CommandID: "cmd_fixture", Epoch: 1}}}
	_, err := NewManagedLocalRoom(context.Background(), testSessionID, managed)
	if ensures != 0 || probes != 1 {
		t.Fatalf("managed startup: err=%v probes=%d ensures=%d", err, probes, ensures)
	}
}
