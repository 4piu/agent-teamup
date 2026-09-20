package codex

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

func TestSendRejectsNullSuccessWithoutPanic(t *testing.T) {
	room := testHTTPRoom(func(request *http.Request) (*http.Response, error) {
		if request.Header.Get("Idempotency-Key") != "stable-operation" {
			t.Fatalf("idempotency key = %q", request.Header.Get("Idempotency-Key"))
		}
		return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader("null\n")), Header: make(http.Header)}, nil
	})
	_, err := room.send(context.Background(), sendRequest{
		IdempotencyKey: "stable-operation", ChannelID: "chn_global",
		RecipientMemberIDs: []string{"mem_other"}, Text: "hello",
	})
	if err == nil || !strings.Contains(err.Error(), "empty message response") {
		t.Fatalf("null success error = %v", err)
	}
}

func TestSendDoesNotRetryApplicationFailure(t *testing.T) {
	calls := 0
	room := testHTTPRoom(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"invalid_request"}}`)), Header: make(http.Header)}, nil
	})
	_, err := room.send(context.Background(), sendRequest{
		IdempotencyKey: "stable-operation", ChannelID: "chn_global",
		RecipientMemberIDs: []string{"mem_other"}, Text: "hello",
	})
	var apiError *localAPIError
	if !errors.As(err, &apiError) || calls != 1 {
		t.Fatalf("application failure = %v, calls = %d", err, calls)
	}
}

func testHTTPRoom(roundTrip roundTripFunc) *localRoom {
	return &localRoom{
		attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID},
		session: roomSession{
			client: &http.Client{Transport: roundTrip}, handle: "session", generation: 1,
		},
		connected: true,
	}
}
