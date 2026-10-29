package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// R-2 deletes these routes. A removed route must reach the ordinary not-found
// handler, including its former methodless twin, rather than authenticate or
// decode a predecessor control request.
func TestWorkerLegacyRoutesAreDeleted(t *testing.T) {
	f := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, f, true)
	member := "mem_00000000000000000000000000"
	for _, route := range []struct{ method, path string }{
		{"POST", "/v1/session/wake-reports"},
		{"POST", "/v1/managed/control-owners:inspect"},
		{"POST", "/v1/managed/control-owners:claim"},
		{"POST", "/v1/managed/control-owners:release"},
		{"POST", "/v1/managed/bindings:register"},
		{"POST", "/v1/managed/recovery-authorities:register"},
		{"POST", "/v1/managed/recovery-authorities/cmd_old:report-result"},
		{"GET", "/v1/service-controls"},
		{"POST", "/v1/service-commands/cmd_00000000000000000000000000:abandon"},
		{"POST", "/v1/service-commands/cmd_00000000000000000000000000:record-cancel"},
		{"POST", "/v1/service-controls/ctl_old:consume"},
		{"POST", "/v1/service-controls/ctl_old:report-result"},
		{"POST", "/v1/service-bindings/old:retire"},
		{"GET", "/v1/members/" + member + "/delivery-fence"},
		{"POST", "/v1/members/" + member + ":fence-deliveries"},
		{"POST", "/v1/members/" + member + ":release-deliveries"},
		{"POST", "/v1/members/" + member + ":recover-deliveries"},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			methods := []string{route.method}
			// Member actions share the existing PATCH member-resource wildcard;
			// it is unrelated to their former POST action dispatch.
			if (!strings.HasPrefix(route.path, "/v1/members/") || strings.HasSuffix(route.path, "/delivery-fence")) && !strings.HasPrefix(route.path, "/v1/service-commands/") {
				methods = append(methods, http.MethodPatch)
			}
			for _, method := range methods {
				response := f.request(method, route.path, `{}`, operator, nil)
				if response.Code != http.StatusNotFound || errorCode(t, response) != "not_found" {
					t.Errorf("%s %s: %d %s", method, route.path, response.Code, response.Body)
				}
			}
			if drainFinalizingRoute(httptest.NewRequest(route.method, route.path, nil)) {
				t.Error("deleted route is still classified as drain finalization")
			}
		})
	}
}
