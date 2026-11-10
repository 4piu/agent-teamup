package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/4piu/agent-teamup/internal/project"
)

func TestPluginpageLauncherReleaseAPIBase(t *testing.T) {
	var got []string
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.RequestURI())
		http.NotFound(w, r)
	}))
	defer source.Close()
	old := http.DefaultTransport
	http.DefaultTransport = source.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = old })
	t.Setenv("TEAMUP_RELEASE_API_BASE", source.URL+"/releases")
	p, err := project.Init(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := installRelease(p, "webui", "1.2.3"); err == nil {
		t.Fatal("missing release accepted")
	}
	if len(got) != 2 || got[0] != "/releases/tags/v1.2.3" || got[1] != "/releases/tags/1.2.3" {
		t.Fatalf("release API requests %q", got)
	}
}
