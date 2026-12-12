package teamup

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestServiceContextCarriesCombinedTemplatesWithEscapedText(t *testing.T) {
	const serviceID = "svc_0123456789abcdefghjkmnpqrs"
	templates, ownSettings := largeConfigSections()
	body := `{"service_id":"` + serviceID + `","launch_purpose":"requested","server_started_at_us":1,` +
		`"config":{"revision":"aaaaaaaaaaaa","sections":{"templates":` + templates + `,"plugin":` + ownSettings + `}}}`
	client := Client{
		document: Bootstrap{ServiceID: serviceID, SessionHandle: "opaque-secret"},
		http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			if request.URL.Path != "/v1/session/service-context" {
				t.Fatalf("request path = %s", request.URL.Path)
			}
			return response(http.StatusOK, body), nil
		})},
	}
	current, err := client.ServiceContext(t.Context())
	if err != nil || current.Config == nil || string(current.Config.Sections["templates"]) != templates ||
		string(current.Config.Sections["plugin"]) != ownSettings {
		t.Fatalf("could not read %d bytes of applied config: %v", len(body), err)
	}
}
