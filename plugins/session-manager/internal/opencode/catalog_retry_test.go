// Reproductions from Codex's review of fc895d01.

package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestCatalogRetryDoesNotInheritLocation(t *testing.T) {
	workspace := filepath.Clean(t.TempDir())
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"location": Location{Directory: workspace}, "data": []any{}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "model", "providerID": "provider", "name": "Model", "enabled": true}}})
	}))
	defer server.Close()
	parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	controller := &Controller{workspace: workspace, baseURL: parsed, password: "secret", client: server.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	models, err := controller.ListModels(ctx)
	if err == nil {
		t.Fatalf("retry without its own location was accepted: models=%+v reads=%d", models, reads.Load())
	}
}

func TestCatalogCancellationIsNotAnEmptyCatalog(t *testing.T) {
	workspace := filepath.Clean(t.TempDir())
	answered := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"location": Location{Directory: workspace}, "data": []any{}})
		select {
		case answered <- struct{}{}:
		default:
		}
	}))
	defer server.Close()
	parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	controller := &Controller{workspace: workspace, baseURL: parsed, password: "secret", client: server.Client()}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := controller.ListModels(ctx); result <- err }()
	<-answered
	// Ensure the response has been read and the loop is waiting between reads.
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-result; err == nil {
		t.Fatal("explicit cancellation became a successful empty catalog")
	}
}
