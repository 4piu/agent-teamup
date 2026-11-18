package conversation

import (
	"context"
	"errors"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// PathCache remembers paths only, never contents. A short-lived adapter value
// can share this cache across reads without retaining a process or actor.
type PathCache struct {
	mu    sync.Mutex
	paths map[string]string
}

func (c *PathCache) Codex(ctx context.Context, home, id string) (string, error) {
	c.mu.Lock()
	path := c.paths[id]
	c.mu.Unlock()
	if path != "" {
		f, err := os.Open(path)
		if err == nil {
			f.Close()
			return path, nil
		}
		c.mu.Lock()
		if c.paths[id] == path {
			delete(c.paths, id)
		}
		c.mu.Unlock()
	}
	var found string
	for _, dir := range []string{"sessions", "archived_sessions"} {
		err := filepath.WalkDir(filepath.Join(home, dir), func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			if !d.IsDir() && strings.HasPrefix(d.Name(), "rollout-") && strings.HasSuffix(d.Name(), id+".jsonl") {
				found = path
				return fs.SkipAll
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if found != "" {
			c.mu.Lock()
			if c.paths == nil {
				c.paths = map[string]string{}
			}
			c.paths[id] = found
			c.mu.Unlock()
			return found, nil
		}
	}
	return "", os.ErrNotExist
}
func Home(env, dir string) (string, error) {
	if v := os.Getenv(env); v != "" {
		return v, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, dir), err
}
func Failure(app string, err error) error {
	if err == nil || errors.Is(err, ErrCursor) {
		return err
	}
	text := app + "'s history couldn't be read."
	if errors.Is(err, os.ErrNotExist) {
		text = app + " has no saved history for this conversation."
	}
	log.Printf("%s history: %v", app, err)
	return &adapter.UserActionError{Text: text, Err: err}
}
