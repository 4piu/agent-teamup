package teamup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/localapi"
)

type failingBody struct{ err error }

func (body failingBody) Read([]byte) (int, error) { return 0, body.err }
func (body failingBody) Close() error             { return nil }

func TestResponsePolicyRemainsManagerOwned(t *testing.T) {
	sentinel := errors.New("body read failed")
	for _, test := range []struct {
		name      string
		status    int
		body      string
		readError bool
		wantError string
		wantCode  string
	}{
		{name: "exact bound", status: 200, body: strings.Repeat(" ", maximumResponseBytes)},
		{name: "oversize success", status: 200, body: strings.Repeat("x", maximumResponseBytes+1), wantError: "size limit"},
		{name: "oversize error loses HTTP identity", status: 409, body: strings.Repeat("x", maximumResponseBytes+1), wantError: "size limit"},
		{name: "error read failure preserved", status: 409, readError: true, wantError: "body read failed"},
		{name: "empty 204", status: 204},
		{name: "nonempty 204 rejected", status: 204, body: "x", wantError: "body with 204"},
		{name: "typed conflict", status: 409, body: `{"error":{"code":"revision_conflict","message":"changed"}}`, wantCode: "revision_conflict"},
		{name: "malformed error keeps HTTP identity", status: 409, body: "not json", wantCode: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &Client{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				result := response(test.status, test.body)
				if test.readError {
					result.Body = failingBody{sentinel}
				}
				return result, nil
			})}}
			status, err := client.do(context.Background(), http.MethodGet, "/v1/test", nil, nil)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("error = %v", err)
				}
				var failure *ResponseError
				if errors.As(err, &failure) {
					t.Fatal("manager read/size error became HTTP error")
				}
				if test.readError && !errors.Is(err, sentinel) {
					t.Fatal("read error cause lost")
				}
			} else if test.status >= 400 {
				var failure *ResponseError
				if !errors.As(err, &failure) || failure.Status != test.status || failure.Code != test.wantCode {
					t.Fatalf("HTTP error = %v", err)
				}
			} else if err != nil || status != test.status {
				t.Fatalf("status=%d error=%v", status, err)
			}
		})
	}
	for _, body := range []string{"not json", `{} {}`} {
		client := &Client{http: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return response(200, body), nil })}}
		var target map[string]any
		if _, err := client.do(context.Background(), http.MethodGet, "/", nil, &target); err == nil {
			t.Fatalf("invalid JSON %q accepted", body)
		}
	}
}

func TestClientUsesSharedTransportAndCallerDeadline(t *testing.T) {
	document, err := DecodeBootstrap(strings.NewReader(validBootstrap))
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(document)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	want := localapi.NewHTTPClient(document.SocketPath)
	defer want.CloseIdleConnections()
	transport, ok := client.http.Transport.(*http.Transport)
	if !ok || !transport.DisableKeepAlives || transport.DialContext == nil || client.http.Timeout != want.Timeout {
		t.Fatal("shared transport policy not used")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	wantDeadline, _ := ctx.Deadline()
	client.http.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		deadline, ok := request.Context().Deadline()
		if !ok || !deadline.Equal(wantDeadline) {
			t.Fatal("caller deadline changed")
		}
		cancel()
		if !errors.Is(request.Context().Err(), context.Canceled) {
			t.Fatal("caller cancellation lost")
		}
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	if _, err := client.do(ctx, http.MethodGet, "/", nil, nil); err != nil {
		t.Fatal(err)
	}
}
