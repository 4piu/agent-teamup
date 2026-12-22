package opencode

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"syscall"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/nativeprocess"
)

// An event stream that ends before it opens, because the server's process is
// ending, leaves the transport error in the chain, so the process's exit is
// waited for and reported with its standard error.
func TestStreamEndingBeforeItOpensIsTheProcessExit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	base, _ := url.Parse(server.URL)
	controller := &Controller{
		baseURL: base, password: "secret", client: &http.Client{Timeout: time.Second},
		done: make(chan struct{}), exit: &nativeprocess.ProcessExit{Wait: errors.New("exit status 1"), Stderr: "refused as root"},
	}
	watchErr := controller.WatchExecutions(context.Background(), func() { t.Error("the stream opened") }, func(ExecutionEvent) {})
	if watchErr == nil || watchErr.Error() != "OpenCode event stream ended" || !errors.Is(watchErr, io.EOF) {
		t.Fatalf("WatchExecutions = %v, want the ended stream with EOF behind it", watchErr)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		close(controller.done)
	}()
	var exit *nativeprocess.ProcessExit
	err := controller.EndedWith(context.Background(), watchErr)
	if !errors.As(err, &exit) || exit.Stderr != "refused as root" || !errors.Is(err, watchErr) {
		t.Fatalf("EndedWith = %v, want the recorded exit", err)
	}
}

// A request that can't reach the server keeps its transport error too.
func TestStreamRequestFailureKeepsItsTransportError(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	base, _ := url.Parse(server.URL)
	server.Close()
	controller := &Controller{baseURL: base, password: "secret", client: &http.Client{Timeout: time.Second}}
	err := controller.WatchExecutions(context.Background(), nil, func(ExecutionEvent) {})
	if err == nil || err.Error() != "OpenCode event stream request failed" || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("WatchExecutions = %v, want the failed request with ECONNREFUSED behind it", err)
	}
}
