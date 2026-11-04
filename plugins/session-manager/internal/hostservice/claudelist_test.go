//go:build linux

package hostservice

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/config"
	"golang.org/x/sys/unix"
)

func TestClaudeListCacheAcrossHostRefreshes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	project := filepath.Join(dir, "projects", "p")
	if e := os.MkdirAll(project, 0700); e != nil {
		t.Fatal(e)
	}
	paths := []string{filepath.Join(project, "12345678-1234-4234-8234-123456789abc.jsonl"), filepath.Join(project, "12345678-1234-4234-8234-123456789abd.jsonl")}
	watches := make([]int, 2)
	for i, p := range paths {
		if e := os.WriteFile(p, []byte("{\"cwd\":\"/project\",\"type\":\"user\",\"message\":{\"content\":\"hello\"}}\n"), 0600); e != nil {
			t.Fatal(e)
		}
		fd, e := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { unix.Close(fd) })
		if _, e := unix.InotifyAddWatch(fd, p, unix.IN_ACCESS); e != nil {
			t.Fatal(e)
		}
		watches[i] = fd
	}
	accessed := func(i int) bool {
		t.Helper()
		buf := make([]byte, 4096)
		n, e := unix.Read(watches[i], buf)
		if errors.Is(e, unix.EAGAIN) {
			return false
		}
		if e != nil {
			t.Fatal(e)
		}
		return n > 0
	}
	var current atomic.Pointer[config.Document]
	current.Store(&config.Document{})
	fs := map[string]Factory{config.ClaudeAdapterID: newClaudeFactory(&current)}
	refresh := func() {
		t.Helper()
		got := readAdapterCandidates(context.Background(), []string{config.ClaudeAdapterID}, fs)
		if len(got[config.ClaudeAdapterID]) != 2 {
			t.Fatal(got)
		}
	}
	refresh()
	for i := range paths {
		if !accessed(i) {
			t.Fatal("first refresh did not read", i)
		}
	}
	refresh()
	for i := range paths {
		if accessed(i) {
			t.Fatal("unchanged heartbeat reread", i)
		}
	}
	f, e := os.OpenFile(paths[0], os.O_APPEND|os.O_WRONLY, 0600)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.WriteString("{}\n"); e != nil {
		t.Fatal(e)
	}
	if e = f.Close(); e != nil {
		t.Fatal(e)
	}
	refresh()
	if !accessed(0) || accessed(1) {
		t.Fatal("size change must read only changed transcript")
	}
	stamp := time.Now().Add(time.Hour)
	if e := os.Chtimes(paths[1], stamp, stamp); e != nil {
		t.Fatal(e)
	}
	refresh()
	if accessed(0) || !accessed(1) {
		t.Fatal("mtime change must read only changed transcript")
	}
	fs[config.ClaudeAdapterID] = newClaudeFactory(&current)
	refresh()
	for i := range paths {
		if !accessed(i) {
			t.Fatal("new host factory must start empty", i)
		}
	}
}
