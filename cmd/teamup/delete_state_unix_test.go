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
	// What `web start` and `web stop` leave in the page server's data folder,
	// written by the page server's own functions: its status, a stop request,
	// and its status lock.
	data := webserver.DataDirectory(root)
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	started := time.Now().UTC()
	generation := webserver.Generation{PID: os.Getpid(), StartedAt: started}
	lock, err := webserver.AcquireStatusLock(context.Background(), data)
	if err != nil {
		t.Fatal(err)
	}
	if err := webserver.WriteStatus(data, webserver.Document{FormatVersion: 1, PID: generation.PID, Listen: "127.0.0.1:0",
		Address: "http://127.0.0.1:1/", StartedAt: started, Pairing: webserver.Pairing{State: "paired", Until: started}}); err != nil {
		t.Fatal(err)
	}
	// A stop that the server consumed, then one it never got to.
	if err := webserver.RequestStop(data, generation); err != nil {
		t.Fatal(err)
	}
	if stopped, err := webserver.ConsumeStop(data, generation); err != nil || !stopped {
		t.Fatalf("stop request consumed = %v, %v", stopped, err)
	}
	if err := webserver.RequestStop(data, generation); err != nil {
		t.Fatal(err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{webserver.StatusFile, "stop-request.json", "webui-status.lock"} {
		if _, err := os.Stat(filepath.Join(data, name)); err != nil {
			t.Fatalf("the page server left no %s: %v", name, err)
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
