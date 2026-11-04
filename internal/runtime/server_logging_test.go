//go:build linux

package runtime

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/logrotate"
)

func TestServerStandardAndHTTPDiagnosticsRotate(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "logs", "server.log")
	writer := logrotate.New(path, func() logrotate.Policy { return logrotate.Policy{MaxBytes: 256, Keep: 20} }, os.Stderr)
	defer writer.Close()
	restore := routeServerLogs(writer)
	defer restore()
	oldFlags := log.Flags()
	log.SetFlags(0)
	defer log.SetFlags(oldFlags)
	for i := 0; i < 30; i++ {
		log.Printf("last-seen DB failure repeated")
	}
	if data, err := os.ReadFile(path); err != nil || len(data) > 256 || !strings.Contains(string(data), "last-seen") {
		t.Fatalf("standard log bypassed rotation: %q %v", data, err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("http-diagnostic") }))
	srv.Config.ErrorLog = newServerHTTPLogger()
	srv.Start()
	defer srv.Close()
	response, _ := srv.Client().Get(srv.URL)
	if response != nil {
		io.Copy(io.Discard, response.Body)
		response.Body.Close()
	}
	var all strings.Builder
	paths, _ := filepath.Glob(path + "*")
	for _, filename := range paths {
		data, _ := os.ReadFile(filename)
		all.Write(data)
	}
	if !strings.Contains(all.String(), "http-diagnostic") {
		t.Fatal("HTTP panic diagnostic bypassed room writer")
	}
}
