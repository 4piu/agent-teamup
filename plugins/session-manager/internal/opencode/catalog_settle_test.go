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

func stagedCatalog(t *testing.T, stages [][]string) (*Controller, *atomic.Int32) {
	t.Helper()
	workspace := filepath.Clean(t.TempDir())
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(reads.Add(1)) - 1
		ids := stages[min(n, len(stages)-1)]
		data := []any{}
		for _, id := range ids {
			data = append(data, map[string]any{"id": id, "providerID": "p", "name": id, "enabled": true})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"location": Location{Directory: workspace}, "data": data})
	}))
	t.Cleanup(server.Close)
	parsed, err := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	return &Controller{workspace: workspace, baseURL: parsed, password: "secret", client: server.Client()}, &reads
}

// AT-346 U-4 / MC-1: the answer is the set two reads in a row agree on.
func TestListModelsWaitsForASettledCatalog(t *testing.T) {
	c, reads := stagedCatalog(t, [][]string{{}, {"a"}, {"a", "b"}, {"a", "b"}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	models, err := c.ListModels(ctx)
	if err != nil || len(models) != 2 || reads.Load() != 4 {
		t.Fatalf("%+v %v reads=%d", models, err, reads.Load())
	}
}

// AT-346 U-4 / MC-2: a catalog still changing at the deadline answers its
// last non-empty read, with a trace note.
func TestListModelsAnswersTheLastReadWithANoteWhenUnsettled(t *testing.T) {
	c, _ := stagedCatalog(t, [][]string{{"a"}, {"a", "b"}, {"a", "b", "c"}, {"a", "b", "c", "d"}, {"a", "b", "c", "d", "e"}, {"a", "b", "c", "d", "e", "f"}})
	var notes []string
	c.trace = func(s string) { notes = append(notes, s) }
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	models, err := c.ListModels(ctx)
	if err != nil || len(models) < 3 || len(notes) != 1 {
		t.Fatalf("%+v %v notes=%v", models, err, notes)
	}
}
