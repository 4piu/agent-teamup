package httpapi

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/4piu/agent-teamup/internal/plugins"
	"github.com/4piu/agent-teamup/internal/session"
)

func sourceUpload(t *testing.T, f *apiFixture, token, filename string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	part, err := m.CreateFormFile("package", filename)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(data)
	m.Close()
	r := httptest.NewRequest("POST", "/v1/plugin-packages", &b)
	r.Header.Set("Content-Type", m.FormDataContentType())
	r.Header.Set("Authorization", session.AuthorizationScheme+" "+token)
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func TestPluginSourceUploadInstallReplay(t *testing.T) {
	f := newAPIFixture(t, nil)
	token, _ := bootstrapOperator(t, f, false)
	p, a := packageProject(t)
	f.server.pluginPackages = p
	f.server.pluginAdministration = a
	data := pluginArchive(t, "fixture.source", "1.2.3", "service", plugins.PluginProtocolVersion)
	staged := sourceUpload(t, f, token, "plugin.tgz", data)
	if staged.Code != 201 {
		t.Fatalf("stage: %d %s", staged.Code, staged.Body)
	}
	var pkg struct {
		ID string `json:"package_id"`
	}
	json.Unmarshal(staged.Body.Bytes(), &pkg)
	route := "/v1/plugin-packages/" + pkg.ID + ":install"
	body := `{"idempotency_key":"source-key"}`
	first := f.request(http.MethodPost, route, body, token, nil)
	if first.Code != 200 {
		t.Fatalf("install: %d %s", first.Code, first.Body)
	}
	replay := f.request(http.MethodPost, route, body, token, nil)
	if replay.Code != 200 || replay.Body.String() != first.Body.String() || a.starts != 1 {
		t.Fatalf("replay: %d %s starts=%d", replay.Code, replay.Body, a.starts)
	}
}
