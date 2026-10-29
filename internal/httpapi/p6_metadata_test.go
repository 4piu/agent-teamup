package httpapi

import (
	"encoding/json"
	"os"
	"testing"
)

func TestP6MetadataExcludesRemovedAuthorities(t *testing.T) {
	raw, err := os.ReadFile("../../protocol/openapi-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	for _, name := range []string{"/v1/service-commands/{command_id}:cancel", "/v1/session/wake-reports"} {
		if _, exists := paths[name]; exists {
			t.Errorf("deleted route %s remains published", name)
		}
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"EffectAuthority", "RecoveryServiceContext", "ServiceControl", "BindingRegistration", "ManagedControlOwner", "ManagedDeliveryFence", "WakeReportRequest", "WakeHealth", "WakeHealthNotice", "ServiceCommandReportReceipt", "ServiceCommandAbandonRequest", "ServiceCommandCancelRecordRequest"} {
		if _, exists := schemas[name]; exists {
			t.Errorf("deleted authority schema %s remains published", name)
		}
	}
	for name, fields := range map[string][]string{"ServiceContext": {"service_generation"}, "PluginStatus": {"runtime_generation"}, "PluginProcess": {"generation"}, "PublicDurableEvent": {"service_generation"}, "ServiceCommand": {"effect_authority", "request_outcome"}, "Member": {"wake_health"}} {
		properties := schemas[name].(map[string]any)["properties"].(map[string]any)
		for _, field := range fields {
			if _, exists := properties[field]; exists {
				t.Errorf("deleted field %s.%s remains published", name, field)
			}
		}
	}
}
