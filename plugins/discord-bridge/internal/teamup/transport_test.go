package teamup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

type failingBody struct{ err error }

func (body failingBody) Read([]byte) (int, error) { return 0, body.err }
func (body failingBody) Close() error             { return nil }

func TestResponsePolicyRemainsBridgeOwned(t *testing.T) {
	sentinel := errors.New("body read failed")
	for _, test := range []struct {
		name      string
		status    int
		body      string
		readError bool
		wantError string
		wantCode  string
	}{
		{name: "larger than manager bound", status: 200, body: strings.Repeat(" ", 1<<20+1)},
		{name: "exact bridge bound", status: 200, body: strings.Repeat(" ", maximumResponseBytes)},
		{name: "oversize success", status: 200, body: strings.Repeat("x", maximumResponseBytes+1), wantError: "size limit"},
		{name: "oversize error keeps HTTP identity", status: 409, body: strings.Repeat("x", 64<<10+1)},
		{name: "error read failure keeps HTTP identity", status: 409, readError: true},
		{name: "empty 204", status: 204},
		{name: "204 body not checked generically", status: 204, body: "x"},
		{name: "typed conflict", status: 409, body: `{"error":{"code":"revision_conflict","message":"changed"}}`, wantCode: "revision_conflict"},
		{name: "malformed error keeps HTTP identity", status: 409, body: "not json"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &Client{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				var body io.ReadCloser = io.NopCloser(strings.NewReader(test.body))
				if test.readError {
					body = failingBody{sentinel}
				}
				return &http.Response{StatusCode: test.status, Body: body}, nil
			})}}
			status, err := client.do(context.Background(), http.MethodGet, "/v1/test", nil, nil, nil, true)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("error = %v", err)
				}
			} else if test.status >= 400 {
				var failure *ResponseError
				if !errors.As(err, &failure) || failure.Status != test.status || failure.Code != test.wantCode {
					t.Fatalf("HTTP error = %v", err)
				}
				if errors.Is(err, sentinel) {
					t.Fatal("bridge error body failure replaced HTTP identity")
				}
			} else if err != nil || status != test.status {
				t.Fatalf("status=%d error=%v", status, err)
			}
		})
	}
	for _, body := range []string{"", "not json", `{} {}`} {
		client := &Client{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}
		var target map[string]any
		if _, err := client.do(context.Background(), http.MethodGet, "/", nil, nil, &target, true); err == nil {
			t.Fatalf("invalid JSON %q accepted", body)
		}
	}
}

func TestStreamPreservesCallerContextAndAcceptHeader(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &Client{document: testBootstrap("unused"), http: &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Context() != ctx || request.Header.Get("Accept") != "text/event-stream" || request.Header.Get("Authorization") != "TeamupSession service-secret" || request.URL.RawQuery != "after_sequence=7" {
			t.Fatalf("stream request changed: %v", request)
		}
		if _, ok := request.Context().Deadline(); ok {
			t.Fatal("stream acquired an ordinary request deadline")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("event: live.snapshot\ndata: {}\n\n"))}, nil
	})}}
	sentinel := errors.New("consumer done")
	if err := client.StreamEvents(ctx, 7, func(context.Context, Event) error { cancel(); return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("consumer error lost: %v", err)
	}
}
