package conversation

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type pausedSearchContext struct {
	context.Context
	entered, release chan struct{}
	once             sync.Once
}

func (c *pausedSearchContext) Err() error {
	c.once.Do(func() { close(c.entered); <-c.release })
	return c.Context.Err()
}

func TestReviewCodexCachedReadDoesNotWaitForAnotherSearch(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "rollout-known.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cache := &PathCache{paths: map[string]string{"known": path}}
	ctx := &pausedSearchContext{Context: context.Background(), entered: make(chan struct{}), release: make(chan struct{})}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = cache.Codex(ctx, home, "missing") }()
	defer func() { close(ctx.release); <-done }()
	<-ctx.entered // The filesystem search has started and is held at one hop.
	found := make(chan error, 1)
	go func() { _, err := cache.Codex(context.Background(), home, "known"); found <- err }()
	select {
	case err := <-found:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(200 * time.Millisecond):
		t.Fatal("cached worker waited for a different worker's filesystem search")
	}
}
