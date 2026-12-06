package opencodeadapter

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"github.com/4piu/agent-teamup/testenv"
)

func feedExecutionStream(t *testing.T, f *fakeNative, stream string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, stream)
	}))
	defer server.Close()
	root := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := opencode.Launch(ctx, opencode.LaunchOptions{Executable: executable, Directory: root, Environment: append(os.Environ(), "TEAMUP_TEST_OPENCODE_PEER="+server.URL), CloseGrace: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	_ = c.WatchExecutions(ctx, nil, func(e opencode.ExecutionEvent) { f.events <- e })
}

func TestMain(m *testing.M) {
	testenv.ScrubHostHarness()
	if addr := os.Getenv("TEAMUP_TEST_OPENCODE_PEER"); addr != "" && strings.Join(os.Args[1:], " ") == "serve --stdio --hostname 127.0.0.1 --port 0" {
		fmt.Printf(`{"url":%q}`+"\n", addr)
		_, err := io.Copy(io.Discard, os.Stdin)
		if err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}
