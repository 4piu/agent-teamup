package webui

import (
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLauncherPageIconRoutes(t *testing.T) {
	server := &launcher{
		entryPath:         "/room/",
		authenticatedPath: "/room/c/paired/",
		aliases:           map[string]bool{"example.com:80": true},
	}
	request := func(method, path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(method, "http://example.com"+path, nil))
		return response
	}
	for _, prefix := range []string{server.entryPath, server.authenticatedPath} {
		for _, icon := range []struct {
			name        string
			size        int
			cornerAlpha uint32
		}{
			{"favicon.png", 64, 0},
			{"apple-touch-icon.png", 180, 0xffff},
		} {
			t.Run(prefix+icon.name, func(t *testing.T) {
				response := request(http.MethodGet, prefix+icon.name)
				if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "image/png" {
					t.Fatalf("response = %d %q, want 200 image/png", response.Code, response.Header().Get("Content-Type"))
				}
				img, err := png.Decode(response.Body)
				if err != nil {
					t.Fatal(err)
				}
				if bounds := img.Bounds(); bounds.Dx() != icon.size || bounds.Dy() != icon.size {
					t.Errorf("PNG bounds = %v, want %d x %d", bounds, icon.size, icon.size)
				}
				_, _, _, corner := img.At(0, 0).RGBA()
				if corner != icon.cornerAlpha {
					t.Errorf("corner alpha = %d, want %d", corner, icon.cornerAlpha)
				}
			})
		}

		for _, path := range []string{
			"favicon.ico", "tile.png", "icons/favicon.png", "favicon.png/", "apple-touch-icon.png/extra",
			"favicon.png?v=1", "apple-touch-icon.png?v=1", "%66avicon.png",
		} {
			if got := request(http.MethodGet, prefix+path).Code; got != http.StatusNotFound {
				t.Errorf("GET %s%s: got %d, want 404", prefix, path, got)
			}
		}
		for _, method := range []string{http.MethodHead, http.MethodPost} {
			for _, path := range []string{"favicon.png", "apple-touch-icon.png"} {
				if got := request(method, prefix+path).Code; got != http.StatusNotFound {
					t.Errorf("%s %s%s: got %d, want 404", method, prefix, path, got)
				}
			}
		}

		shell := request(http.MethodGet, prefix).Body.String()
		for _, attrs := range []string{
			`rel="icon" type="image/png" sizes="64x64" href="./favicon.png"`,
			`rel="apple-touch-icon" href="./apple-touch-icon.png"`,
		} {
			if strings.Count(shell, attrs) != 1 {
				t.Errorf("GET %s: want one head link with %s", prefix, attrs)
			}
		}
	}
}
