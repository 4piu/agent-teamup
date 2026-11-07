package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestContextuseModelCatalogWindow(t *testing.T) {
	folder := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"location": Location{Directory: folder}, "data": []any{map[string]any{"id": "fake-model", "providerID": "fakeprov", "name": "Fake model", "enabled": true, "limit": map[string]any{"context": 64000, "output": 4000}}, map[string]any{"id": "no-window", "providerID": "fakeprov", "name": "No window", "enabled": true}}})
	}))
	defer server.Close()
	base, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	c := &Controller{workspace: folder, baseURL: base, client: server.Client()}
	models, err := c.ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].ContextWindow == nil || *models[0].ContextWindow != 64000 || models[1].ContextWindow != nil {
		t.Fatalf("models=%+v", models)
	}
}
