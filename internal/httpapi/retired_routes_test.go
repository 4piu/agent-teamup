package httpapi

import (
	"net/http"
	"testing"
)

// P2 D14: the replaced project and room settings routes are gone, so every
// method on them is a plain 404, not a 405 from the method-mismatch twins.
func TestRetiredSettingsRoutesAreNotFound(t *testing.T) {
	fixture := newAPIFixture(t, nil)
	operator, _ := bootstrapOperator(t, fixture, true)
	for _, path := range []string{
		"/v1/project/limits",
		"/v1/project/settings",
		"/v1/project/agents-after-server-restart",
		"/v1/room/settings",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodPost, http.MethodDelete} {
			body := ""
			if method == http.MethodPut || method == http.MethodPatch || method == http.MethodPost {
				body = "{}"
			}
			if response := fixture.request(method, path, body, operator, nil); response.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d, want 404 (body %s)", method, path, response.Code, response.Body.String())
			}
		}
	}
}
