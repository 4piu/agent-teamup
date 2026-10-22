package httpapi

import (
	"github.com/4piu/agent-teamup/internal/plugins"
	"testing"
)

func TestQuotaClearDispatchCarriesEffectAuthority(t *testing.T) {
	value := plugins.ServiceCommand{ID: "cmd_clear", OperationID: "worker.clear", State: plugins.ServiceCommandDispatched, EffectEpoch: 7}
	document := serviceCommandToDocument(value)
	if document.EffectAuthority == nil || document.EffectAuthority.CommandID != value.ID || document.EffectAuthority.Epoch != 7 {
		t.Fatalf("clear authority=%+v", document.EffectAuthority)
	}
	value.State = plugins.ServiceCommandSucceeded
	if serviceCommandToDocument(value).EffectAuthority != nil {
		t.Fatal("terminal read exposed dispatch authority")
	}
}
