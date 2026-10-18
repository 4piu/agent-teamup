package opencode

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestMessagesReadsNewestFirstWithCursorAndTolerantRecords(t *testing.T) {
	const session = "ses_eb3d81956ffejockKCkO9LElzH"
	var queries []url.Values
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		user, password, ok := request.BasicAuth()
		if !ok || user != "opencode" || password != "secret" || request.URL.Path != "/api/session/"+session+"/message" {
			http.Error(writer, "bad", http.StatusUnauthorized)
			return
		}
		queries = append(queries, request.URL.Query())
		if request.URL.Query().Get("cursor") == "c1" {
			_, _ = writer.Write([]byte(`{"data":[{"id":"msg_a","type":"user","newField":{"x":1}}],"cursor":{"next":null}}`))
			return
		}
		_, _ = writer.Write([]byte(`{"data":[{"id":"msg_c","type":"idle","future":true},{"id":"msg_b","type":"somethingnew"}],"cursor":{"next":"c1","previous":"p"},"extra":1}`))
	}))
	defer server.Close()
	base, _ := url.Parse(server.URL)
	controller := &Controller{baseURL: base, password: "secret", client: &http.Client{Timeout: time.Second}}

	first, err := controller.Messages(context.Background(), session, "", 2)
	if err != nil || len(first.Records) != 2 || first.Next != "c1" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if queries[0].Get("order") != "desc" || queries[0].Get("limit") != "2" || queries[0].Get("cursor") != "" {
		t.Fatalf("first query = %v", queries[0])
	}
	last, err := controller.Messages(context.Background(), session, "c1", 2)
	if err != nil || len(last.Records) != 1 || last.Next != "" {
		t.Fatalf("last = %+v, %v", last, err)
	}
	if queries[1].Get("order") != "" || queries[1].Get("cursor") != "c1" {
		t.Fatalf("a cursor must not be combined with an order: %v", queries[1])
	}
	if _, err := controller.Messages(context.Background(), session, "", 1000); err == nil {
		t.Fatal("a limit beyond the server maximum must be refused")
	}
	if _, err := controller.Messages(context.Background(), "../x", "", 1); err == nil {
		t.Fatal("a malformed session ID must be refused")
	}
}

func TestMessagesUnknownSessionAndServerFailure(t *testing.T) {
	const session = "ses_eb3d81956ffejockKCkO9LElzH"
	mode := "missing"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if mode == "missing" {
			http.Error(writer, `{"_tag":"SessionNotFoundError"}`, http.StatusNotFound)
			return
		}
		http.Error(writer, "boom", http.StatusInternalServerError)
	}))
	defer server.Close()
	base, _ := url.Parse(server.URL)
	controller := &Controller{baseURL: base, password: "secret", client: &http.Client{Timeout: time.Second}}
	if _, err := controller.Messages(context.Background(), session, "", 5); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("404 = %v", err)
	}
	mode = "broken"
	if _, err := controller.Messages(context.Background(), session, "", 5); err == nil || errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("500 = %v", err)
	}
}
