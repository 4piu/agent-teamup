package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDiscoverRuntimeAcceptsOnlyHealthyStableDocuments(t *testing.T) {
	project := t.TempDir()
	socket := fmt.Sprintf("@teamup-v1-u%d-prj_00000000000000000000000000", os.Geteuid())
	running := func(phase, lastUse, deadline, holds string) string {
		return fmt.Sprintf(`{"project_id":"prj_00000000000000000000000000","state":"running","pid":42,"socket_path":"%s","compatibility":"compatible","reachable":true,"live_data_available":true,"on_demand":true,"manual_hold":false,"phase":%s,"last_use_at":%s,"idle_deadline_at":%s,"work_holds":%s}`,
			socket, phase, lastUse, deadline, holds)
	}
	for name, document := range map[string]string{
		"startup grace": running(`"startup_grace"`, `null`, `"2026-10-09T00:00:30Z"`, `null`),
		"active":        running(`"active"`, `"2026-10-09T00:00:00Z"`, `"2026-10-09T00:10:00Z"`, `{"observed_at":"2026-10-09T00:00:00Z","delivery_input":0,"command_dispatch":0,"control_outbox":0,"manager_work":0}`),
		"held":          running(`"held"`, `null`, `null`, `null`),
	} {
		t.Run(name, func(t *testing.T) {
			value, err := discoverRuntime(discoveryScript(t, document), project)
			if err != nil || value.State != "running" || value.Phase == nil {
				t.Fatalf("discoverRuntime() = %#v, %v", value, err)
			}
		})
	}
	for name, document := range map[string]string{
		"starting":           `{"project_id":"prj_00000000000000000000000000","state":"starting","pid":42,"socket_path":"/tmp/server.sock","on_demand":true,"manual_hold":false,"phase":null,"last_use_at":null,"idle_deadline_at":null,"work_holds":null}`,
		"unknown field":      strings.Replace(running(`"active"`, `null`, `null`, `null`), `"manual_hold"`, `"secret":"x","manual_hold"`, 1),
		"removed idle_grace": strings.Replace(running(`"active"`, `null`, `null`, `null`), `"state":"running"`, `"state":"idle_grace"`, 1),
		"removed presence":   strings.Replace(running(`"active"`, `null`, `null`, `null`), `"manual_hold"`, `"presence_demand":false,"manual_hold"`, 1),
		"running no phase":   running(`null`, `null`, `null`, `null`),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := discoverRuntime(discoveryScript(t, document), project); err == nil {
				t.Fatal("discoverRuntime accepted unsafe document")
			}
		})
	}
}

func discoveryScript(t *testing.T, document string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "teamup")
	data := []byte("#!/bin/sh\nprintf '%s\\n' '" + document + "'\n")
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRequestsCarryExplicitIntent(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan []string, 4)
	server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		seen <- request.Header.Values(intentHeader)
		writer.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	client := newPublicClient(runtimeDiscovery{ProjectID: "prj_x", SocketPath: socket})
	ctx := context.Background()
	if err := client.request(ctx, http.MethodPost, "/v1/session:heartbeat", nil, "h", nil); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; len(got) != 1 || got[0] != intentPassive {
		t.Fatalf("default intent = %v", got)
	}
	if err := client.requestHeaders(ctx, http.MethodPost, "/v1/messages", []byte(`{}`), "h", useHeaders(map[string]string{"Idempotency-Key": "k"}), nil); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; len(got) != 1 || got[0] != intentUse {
		t.Fatalf("tool intent = %v", got)
	}
}

func TestLostResponseModeCompletesRequestAndDropsReply(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	handled := make(chan string, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// The reply is written only after the request context is still live,
		// proving the client did not hang up before the server finished.
		select {
		case <-request.Context().Done():
			handled <- "cancelled"
			return
		case <-time.After(50 * time.Millisecond):
		}
		handled <- request.Method + " " + request.URL.Path + " " + request.Header.Get("Idempotency-Key") + " " + request.Header.Get(intentHeader)
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte(`{"message":{"id":"msg_x"}}`))
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	client := newPublicClient(runtimeDiscovery{ProjectID: "prj_x", SocketPath: socket})
	if err := client.requestDiscardingResponse(context.Background(), http.MethodPost, "/v1/messages", []byte(`{}`), "h",
		useHeaders(map[string]string{"Idempotency-Key": "k"})); err != nil {
		t.Fatal(err)
	}
	if got := <-handled; got != "POST /v1/messages k use" {
		t.Fatalf("server observed %q", got)
	}
}
