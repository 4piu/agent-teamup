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
	ctx, cancel := context.WithTimeout(context.Background(), 2700*time.Millisecond)
	defer cancel()
	models, err := c.ListModels(ctx)
	if err != nil || len(models) < 3 || len(notes) != 1 {
		t.Fatalf("%+v %v notes=%v", models, err, notes)
	}
}

func shortenCatalogBounds(bound, margin time.Duration) func() {
	oldBound, oldMargin := catalogSettleBound, catalogDeadlineMargin
	catalogSettleBound, catalogDeadlineMargin = bound, margin
	return func() { catalogSettleBound, catalogDeadlineMargin = oldBound, oldMargin }
}

// MC-2: the last non-empty read answers even when the final read is empty.
func TestListModelsAnswersTheLastNonEmptyReadAfterAFinalEmptyOne(t *testing.T) {
	c, _ := stagedCatalog(t, [][]string{{"a"}, {"a", "b"}, {}})
	var notes []string
	c.trace = func(s string) { notes = append(notes, s) }
	defer shortenCatalogBounds(900*time.Millisecond, 2*time.Second)()
	models, err := c.ListModels(context.Background())
	if err != nil || len(models) != 2 || len(notes) != 1 {
		t.Fatalf("%+v %v notes=%v", models, err, notes)
	}
}

// MC-1 and MC-2 without a caller deadline: the first non-empty read is not
// final, and an unsettled catalog answers its last read at the settle bound.
func TestListModelsWithoutADeadlineSettlesAndIsBounded(t *testing.T) {
	c, reads := stagedCatalog(t, [][]string{{"a"}, {"a", "b"}, {"a", "b"}})
	models, err := c.ListModels(context.Background())
	if err != nil || len(models) != 2 || reads.Load() != 3 {
		t.Fatalf("%+v %v reads=%d", models, err, reads.Load())
	}
	stages := [][]string{}
	for i := 1; i < 40; i++ {
		set := []string{}
		for j := 0; j < i; j++ {
			set = append(set, string(rune('a'+j%26))+string(rune('a'+j/26)))
		}
		stages = append(stages, set)
	}
	c, _ = stagedCatalog(t, stages)
	var notes []string
	c.trace = func(s string) { notes = append(notes, s) }
	defer shortenCatalogBounds(600*time.Millisecond, 2*time.Second)()
	models, err = c.ListModels(context.Background())
	if err != nil || len(models) < 2 || len(notes) != 1 {
		t.Fatalf("%+v %v notes=%v", len(models), err, notes)
	}
}

// Review finding 1: a catalog that changes on every slow read never turns the
// caller's deadline into an error.
func TestListModelsNeverFailsAtTheCallersDeadlineAfterAModelWasSeen(t *testing.T) {
	workspace := filepath.Clean(t.TempDir())
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(60 * time.Millisecond)
		n := int(reads.Add(1))
		data := []any{}
		for i := 0; i < n; i++ {
			data = append(data, map[string]any{"id": string(rune('a' + i)), "providerID": "p", "name": "m", "enabled": true})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"location": Location{Directory: workspace}, "data": data})
	}))
	defer server.Close()
	parsed, _ := parseStartup([]byte(`{"url":"` + server.URL + `"}`))
	c := &Controller{workspace: workspace, baseURL: parsed, password: "secret", client: server.Client()}
	for range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 2650*time.Millisecond)
		models, err := c.ListModels(ctx)
		cancel()
		reads.Store(0)
		if err != nil || len(models) == 0 {
			t.Fatalf("%d %v", len(models), err)
		}
	}
}
