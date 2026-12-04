package packageacquire

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPluginCatalogStatesAndOrdering(t *testing.T) {
	for _, code := range []int{404, 503, 403, 429} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
			defer source.Close()
			result := ReadPluginCatalog(context.Background(), source.Client(), source.URL, ChannelStable)
			want := "unreachable"
			if code == 404 {
				want = "none"
			}
			if result.State != want {
				t.Fatalf("got %+v, want %s", result, want)
			}
		})
	}
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[`)
		for i := 1; i <= 25; i++ {
			if i > 1 {
				fmt.Fprint(w, ",")
			}
			fmt.Fprintf(w, `{"tag_name":"v1.0.%d","assets":[{"name":"teamup-webui_1.0.%d_linux_amd64.tar.gz","browser_download_url":"https://example.test/a"},{"name":"teamup-webui_1.0.%d_linux_amd64.tar.gz.sha256","browser_download_url":"https://example.test/s"}]}`, i, i, i)
		}
		fmt.Fprint(w, `]`)
	}))
	defer source.Close()
	result := ReadPluginCatalog(context.Background(), source.Client(), source.URL, ChannelStable)
	if result.State != "available" || len(result.Plugins) != 1 || len(result.Plugins[0].Versions) != 20 || result.Plugins[0].Versions[0] != "1.0.25" || result.Plugins[0].Versions[19] != "1.0.6" {
		t.Fatalf("catalog %+v", result)
	}
}

type catalogTransport func(*http.Request) (*http.Response, error)

func (f catalogTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestPluginCatalogFilteringAndDeadline(t *testing.T) {
	for _, body := range []string{`[]`, `[{"tag_name":"v1.0.0","draft":true}]`, `[{"tag_name":"v1.0.0","prerelease":true}]`, `[{"tag_name":"v1.0.0-rc.1"}]`, `[{"tag_name":"v1.0.0","assets":[{"name":"teamup-webui_1.0.0_linux_amd64.tar.gz","browser_download_url":"https://example.test/a"}]}]`} {
		source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
		got := ReadPluginCatalog(context.Background(), source.Client(), source.URL, ChannelStable)
		source.Close()
		if got.State != "none" || len(got.Plugins) != 0 {
			t.Fatalf("body %s => %+v", body, got)
		}
	}
	for _, failure := range []error{context.DeadlineExceeded, errors.New("network failure")} {
		client := &http.Client{Transport: catalogTransport(func(r *http.Request) (*http.Response, error) {
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) > 10*time.Second {
				t.Error("missing 10 s total budget")
			}
			return nil, failure
		})}
		if got := ReadPluginCatalog(context.Background(), client, "https://example.test/releases", ChannelStable); got.State != "unreachable" {
			t.Fatalf("network %+v", got)
		}
	}
}
