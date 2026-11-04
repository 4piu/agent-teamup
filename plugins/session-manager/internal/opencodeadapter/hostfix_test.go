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

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
)

func TestHostfixQuotaExecutionRequiresUser(t *testing.T) {
	f := newFake()
	a := fakeAdapter(f)
	es, err := a.Start(context.Background(), launch())
	if err != nil {
		t.Fatal(err)
	}
	defer a.Stop(context.Background(), launch().Subject)
	event(t, es, adapter.Idle)
	// Use the real SSE decoder so classification depends on the native field,
	// rather than matching words in a failure message.
	serverEvent := `data: {"type":"server.connected","data":{}}

data: {"type":"session.execution.failed","data":{"sessionID":"` + sid + `","error":{"type":"provider.quota","message":"Free usage limit reached","status":429}}}

`
	feedExecutionStream(t, f, serverEvent)
	select {
	case e := <-es:
		if e.Kind != adapter.Error || a.Classify(e.Err) != adapter.QuotaExhausted {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("missing quota event")
	}
}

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
