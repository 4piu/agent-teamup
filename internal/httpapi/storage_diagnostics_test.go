package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/diskusage"
	"github.com/4piu/agent-teamup/internal/settings"
)

func TestStorageDiagnosticsMeasuresAndUsesLiveThreshold(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	operator, _ := bootstrapOperator(t, f, true)
	agent, _ := bootstrapTestAgent(t, f, "storage-reader")
	root := filepath.Dir(filepath.Dir(filepath.Dir(f.store.Path())))
	directory := filepath.Join(root, ".teamup/data/attachments")
	t.Cleanup(func() { os.RemoveAll(filepath.Join(root, ".teamup")) })
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "file"), []byte("1234"), 0600); err != nil {
		t.Fatal(err)
	}
	f.repo.SettingsHolder().UpdateForTest(func(s *settings.Settings) { s.AttachmentsWarnBytes = 2 << 20 })
	response := f.request(http.MethodGet, "/v1/diagnostics/storage", "", operator, nil)
	if response.Code != 200 {
		t.Fatal(response.Code, response.Body.String())
	}
	assertContractSchema(t, "/components/schemas/StorageDiagnostics", response.Body.Bytes())
	var value diskusage.Storage
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	if value.AttachmentsBytes != 4 || value.AttachmentsWarnBytes != 2<<20 {
		t.Fatal(value)
	}
	response = f.request(http.MethodGet, "/v1/diagnostics/storage", "", agent, nil)
	if response.Code != 403 || !strings.Contains(response.Body.String(), "operation is not authorized") {
		t.Fatal(response.Code, response.Body.String())
	}
	os.RemoveAll(directory)
	os.WriteFile(directory, []byte("not a directory"), 0600)
	response = f.request(http.MethodGet, "/v1/diagnostics/storage", "", operator, nil)
	if response.Code != 500 || !strings.Contains(response.Body.String(), "storage_unavailable") || !strings.Contains(response.Body.String(), "Couldn't measure attachments:") {
		t.Fatal(response.Code, response.Body.String())
	}
	assertContractSchema(t, "/components/schemas/ErrorBody", response.Body.Bytes())
}

// SCALEDISK retains the shared error envelope, including empty details.
func TestStorageErrorMatchesSliceInterface(t *testing.T) {
	f := newAPIFixture(t, AgentBootstrapPolicyFunc(func(context.Context, AgentBootstrapRequest) error { return nil }))
	agent, _ := bootstrapTestAgent(t, f, "storage-error-reader")
	response := f.request(http.MethodGet, "/v1/diagnostics/storage", "", agent, nil)
	var body struct {
		Error map[string]any `json:"error"`
	}
	json.Unmarshal(response.Body.Bytes(), &body)
	assertContractSchema(t, "/components/schemas/ErrorBody", response.Body.Bytes())
	if details, ok := body.Error["details"].(map[string]any); !ok || len(details) != 0 {
		t.Fatalf("details: %s", response.Body.String())
	}
	if len(body.Error) != 3 || body.Error["code"] != "forbidden" || body.Error["message"] != "operation is not authorized" {
		t.Fatalf("does not match slice ErrorBody: %s", response.Body.String())
	}
}
