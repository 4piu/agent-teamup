package opencodeadapter

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

func feedExecutionStream(t *testing.T, f *fakeNative, stream string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, stream)
	}))
	defer server.Close()
	root := t.TempDir()
	executable := filepath.Join(root, "opencode")
	script := "#!/bin/sh\nprintf '%s\\n' '{\"url\":\"" + server.URL + "\"}'\ncat >/dev/null\n"
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := opencode.Launch(ctx, opencode.LaunchOptions{Executable: executable, Directory: root, CloseGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	_ = c.WatchExecutions(ctx, nil, func(e opencode.ExecutionEvent) { f.events <- e })
}
