//go:build acceptance

package followup

import "testing"

type catalogRow struct {
	Case  string
	Tests []string // executable tests; empty means planned, not yet coded
	Stage string
}

// Every follow-up case id from the independent case list (notes 5564e47).
// A row with no tests is planned, never dropped; installed FUC-9 is P8-stage.
var catalog = []catalogRow{
	{"FUC-1a..1j", nil, "piece: needs member override files; planned next"},
	{"FUC-2a", []string{"TestFUC2aNoSendRateLimit"}, "piece"},
	{"FUC-2b..2f", nil, "planned (2d/11 need the service session route)"},
	{"FUC-3a,3b", []string{"TestFUC3aMinimumProtocolOnEveryRoute"}, "piece"},
	{"FUC-3d", []string{"TestFUC3dProtocolFieldShapes"}, "piece"},
	{"FUC-3c,3e..3h", nil, "planned (3e/3f real connector and test-build minimum flag: not named at base)"},
	{"FUC-4a,4b", []string{"TestFUC4TabsCoexistAndReplaceOnlyThemselves"}, "piece"},
	{"FUC-4i", []string{"TestFUC4iInvalidTabRefused"}, "piece"},
	{"FUC-4c..4h,4j", nil, "planned"},
	{"FUC-5a..5h", nil, "planned (5f reads server_stop from service-session rows on a VACUUM INTO copy)"},
	{"FUC-6a..6g", nil, "planned (needs a fixture host bundle with config_schemas)"},
	{"FUC-7a..7d", nil, "planned"},
	{"FUC-8a..8d", nil, "documentation read, no test code"},
	{"FUC-9a..9g", nil, "installed smoke, separately authorized, P8 stage; not coded here"},
	{"FUC-10a..10h", nil, "planned (VACUUM INTO copy of logical_sessions)"},
	{"FUC-11a..11e", nil, "planned (POST /v1/services/{service_id}/changes as a service session)"},
}

func TestCatalogHasEveryRow(t *testing.T) {
	if len(catalog) != 16 {
		t.Fatalf("catalog has %d rows, want 16", len(catalog))
	}
}
