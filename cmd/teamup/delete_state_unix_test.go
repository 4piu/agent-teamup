//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/destroy"
	"github.com/4piu/agent-teamup/internal/plugins/webserver"
	"github.com/4piu/agent-teamup/internal/project"
)

// `teamup delete` removes everything Teamup itself wrote: a project that has
// checked for updates and has started and stopped its web page server leaves
// no .teamup behind.
func TestDeleteRemovesUpdateCheckAndWebServerState(t *testing.T) {
	selected, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := selected.Root
	if err := os.MkdirAll(filepath.Join(root, ".teamup", "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeUpdateCache(root, updateCheckFile{CheckedAt: time.Now().UTC(), Channel: "stable", Newest: map[string]string{"core": "1.0.0"}})
	if _, err := os.Stat(updateCheckPath(root)); err != nil {
		t.Fatal(err)
	}
	// What `web start` and `web stop` leave in the page server's data folder.
	data := webserver.DataDirectory(root)
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := webserver.RequestStop(data, webserver.Generation{PID: 1, StartedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{webserver.StatusFile, "stop-request.json.claimed", "webui-server.lock", "webui-status.lock"} {
		if err := os.WriteFile(filepath.Join(data, name), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	plan, err := destroy.Preview(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Retained) != 0 {
		t.Fatalf("Teamup's own files would be kept: %v", plan.Retained)
	}
	if err := destroy.Execute(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".teamup")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf(".teamup remains after delete: %v", err)
	}
}
