package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAttachmentProxyStreamsMultipartPastJSONCapAndKeepsDownloadHeaders(t *testing.T) {
	core := newCoreClient("unused", nil)
	core.tabs = map[tabLoadKey]*tabConn{{testTabID, testLoadID}: {clientID: testClientID, handle: testCoreHandle}}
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
	instance, cookie, _ := activatedTestLauncher(core)
	call := func(method, route, media string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "http://127.0.0.1:12345"+route, strings.NewReader(strings.Repeat("x", maximumBrowserBodyBytes+1)))
		addTestBrowserIdentity(request)
		request.AddCookie(cookie)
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

func TestAttachmentProxyForwardsRanges(t *testing.T) {
	core := newCoreClient("unused", nil)
	core.tabs = map[tabLoadKey]*tabConn{{testTabID, testLoadID}: {clientID: testClientID, handle: testCoreHandle}}
	const etag = `"attachment"`
	data := strings.Repeat("a", 100) + strings.Repeat("b", 100) + strings.Repeat("c", 100)
	var receivedRange, receivedIfRange string
	core.httpClient.Transport = budgetTransport(func(request *http.Request) (*http.Response, error) {
		receivedRange = request.Header.Get("Range")
		receivedIfRange = request.Header.Get("If-Range")
		room := httptest.NewRecorder()
		room.Header().Set("ETag", etag)
		http.ServeContent(room, request, "clip.mp4", time.Time{}, strings.NewReader(data))
		return room.Result(), nil
	})
	instance, cookie, _ := activatedTestLauncher(core)
	const route = "/api/v1/attachments/att_test"
	for _, tc := range []struct {
		name, requestedRange, ifRange string
		status                        int
		contentRange, acceptRanges    string
		body                          string
	}{
		{"matching If-Range", "bytes=100-199", etag, http.StatusPartialContent, "bytes 100-199/300", "bytes", data[100:200]},
		{"stale If-Range", "bytes=100-199", `"old"`, http.StatusOK, "", "bytes", data},
		{"unsatisfiable", "bytes=300-399", "", http.StatusRequestedRangeNotSatisfiable, "bytes */300", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:12345"+route, nil)
			addTestBrowserIdentity(request)
			request.AddCookie(cookie)
			request.Header.Set("Range", tc.requestedRange)
			if tc.ifRange != "" {
				request.Header.Set("If-Range", tc.ifRange)
			}
			writer := httptest.NewRecorder()
			instance.proxyAPI(writer, request, route)
			if receivedRange != tc.requestedRange || receivedIfRange != tc.ifRange {
				t.Errorf("room received Range=%q If-Range=%q", receivedRange, receivedIfRange)
			}
			if writer.Code != tc.status || writer.Header().Get("Content-Range") != tc.contentRange ||
				writer.Header().Get("Accept-Ranges") != tc.acceptRanges {
				t.Errorf("proxy response = %d %v, want %d, Content-Range=%q, Accept-Ranges=%q",
					writer.Code, writer.Header(), tc.status, tc.contentRange, tc.acceptRanges)
			}
			if tc.body != "" && writer.Body.String() != tc.body {
				t.Errorf("response body = %d bytes, want %d bytes from the requested representation", writer.Body.Len(), len(tc.body))
			}
		})
	}
}
