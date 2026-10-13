package webui

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAttachmentProxyStreamsMultipartPastJSONCapAndKeepsDownloadHeaders(t *testing.T) {
	core := newCoreClient("unused", nil)
	core.handle = testCoreHandle
	var length int64
	var readError error
	core.httpClient.Transport = budgetTransport(func(request *http.Request) (*http.Response, error) {
		if _, bounded := request.Context().Deadline(); bounded {
			t.Fatal("upload gained a deadline")
		}
		if request.Method == http.MethodPost {
			if request.Header.Get(intentHeader) != intentUse || request.Header.Get("Idempotency-Key") != "files" {
				t.Fatal("upload lost intent/key")
			}
			length, readError = io.Copy(io.Discard, request.Body)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}, "Content-Length": {"3"},
			"Content-Disposition": {"inline; filename*=UTF-8''a.log"}, "Cache-Control": {"private"}, "Etag": {"digest"}, "X-Content-Type-Options": {"nosniff"}},
			Body: io.NopCloser(strings.NewReader("log"))}, nil
	})
	instance := &launcher{core: core, stopped: context.Background(), browserCookieName: "test-cookie", browserCookie: "cookie", csrfToken: "csrf", signedIn: true}
	call := func(method, route, media string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "http://127.0.0.1:12345"+route, strings.NewReader(strings.Repeat("x", maximumBrowserBodyBytes+1)))
		request.AddCookie(&http.Cookie{Name: "test-cookie", Value: "cookie"})
		request.Header.Set("Origin", "http://127.0.0.1:12345")
		request.Header.Set("X-Teamup-CSRF", "csrf")
		request.Header.Set("Idempotency-Key", "files")
		request.Header.Set("Content-Type", media)
		writer := httptest.NewRecorder()
		instance.proxyAPI(writer, request, route)
		return writer
	}
	upload := call(http.MethodPost, "/api/v1/messages", "multipart/form-data; boundary=stream")
	if upload.Code != 200 || length != maximumBrowserBodyBytes+1 || readError != nil {
		t.Fatalf("multipart=%d bytes=%d err=%v", upload.Code, length, readError)
	}
	call(http.MethodPost, "/api/v1/messages", "application/json")
	if length != maximumBrowserBodyBytes || readError == nil {
		t.Fatalf("JSON cap lost: bytes=%d err=%v", length, readError)
	}
	download := call(http.MethodGet, "/api/v1/attachments/att_test", "")
	for _, name := range []string{"Content-Length", "Content-Disposition", "Cache-Control", "ETag", "X-Content-Type-Options"} {
		if download.Header().Get(name) == "" || len(download.Header().Values(name)) != 1 {
			t.Fatalf("download header %s=%v", name, download.Header().Values(name))
		}
	}
	if download.Header().Get("Content-Disposition") != "inline; filename*=UTF-8''a.log" || download.Body.String() != "log" {
		t.Fatalf("download=%+v %q", download.Header(), download.Body.String())
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		if _, allowed := browserRouteAllowed(method, "/v1/attachments/att_test", ""); !allowed {
			t.Fatalf("%s attachment refused", method)
		}
	}
	if _, allowed := browserRouteAllowed(http.MethodPost, "/v1/attachments/att_test", ""); allowed {
		t.Fatal("unexpected attachment write route")
	}
}
